package governance

import (
	"context"
	"crypto/md5"
	"datahub-service/service/database"
	"datahub-service/service/models"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/robfig/cron/v3"
	"gorm.io/gorm"
)

// ErrMetadataCollectRunning 并发采集冲突错误
var ErrMetadataCollectRunning = errors.New("元数据采集正在进行中，请稍后重试")

var (
	metadataCollectRunning atomic.Bool
	metadataSchedulerOnce  sync.Once
	metadataCron           *cron.Cron
)

type collectedMetadataObject struct {
	ObjectKind string
	ObjectID   string
	Name       string
	Content    map[string]any
}

type lineageEdgeKey struct {
	SourceID     string
	SourceType   string
	TargetID     string
	TargetType   string
	RelationType string
	Description  string
}

// CollectMetadata 执行元数据自动采集并重建系统血缘
func (s *GovernanceService) CollectMetadata(ctx context.Context, objectTypes []string, operator, triggerType string) (*CollectMetadataResponse, error) {
	if !metadataCollectRunning.CompareAndSwap(false, true) {
		return nil, ErrMetadataCollectRunning
	}
	defer metadataCollectRunning.Store(false)

	if operator == "" {
		operator = "system"
	}
	if triggerType == "" {
		triggerType = "manual"
	}

	started := time.Now()
	logRecord := &models.MetadataCollectLog{
		ID:          uuid.NewString(),
		TriggerType: triggerType,
		Status:      "running",
		StartedAt:   started,
		CreatedBy:   operator,
	}

	// 先落库一条 running 日志（忽略错误以免阻塞采集）
	_ = s.db.WithContext(ctx).Create(logRecord).Error

	want := buildObjectTypeFilter(objectTypes)
	schemaSvc := database.NewSchemaService(s.db)

	var objects []collectedMetadataObject
	var collectErrs []string

	if want["interface"] {
		items, err := s.collectBasicInterfaces(ctx, schemaSvc)
		if err != nil {
			collectErrs = append(collectErrs, fmt.Sprintf("采集基础接口失败: %v", err))
		} else {
			objects = append(objects, items...)
		}
	}

	if want["thematic_interface"] {
		items, err := s.collectThematicInterfaces(ctx, schemaSvc)
		if err != nil {
			collectErrs = append(collectErrs, fmt.Sprintf("采集主题接口失败: %v", err))
		} else {
			objects = append(objects, items...)
		}
	}

	if want["api_interface"] {
		items, err := s.collectAPIInterfaces(ctx)
		if err != nil {
			collectErrs = append(collectErrs, fmt.Sprintf("采集API接口失败: %v", err))
		} else {
			objects = append(objects, items...)
		}
	}

	if want["data_source"] {
		items, err := s.collectDataSources(ctx)
		if err != nil {
			collectErrs = append(collectErrs, fmt.Sprintf("采集数据源失败: %v", err))
		} else {
			objects = append(objects, items...)
		}
	}

	now := time.Now()
	var total, createdCount, updatedCount, failedCount int

	for _, obj := range objects {
		total++
		var existing models.Metadata
		err := s.db.WithContext(ctx).
			Where("related_object_type = ? AND related_object_id = ?", obj.ObjectKind, obj.ObjectID).
			First(&existing).Error

		obj.Content["collected_at"] = now.Format(time.RFC3339)

		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			if _, ok := obj.Content["custom"]; !ok {
				obj.Content["custom"] = map[string]any{}
			}
			objType := obj.ObjectKind
			objID := obj.ObjectID
			m := models.Metadata{
				ID:                uuid.NewString(),
				Type:              "technical",
				Name:              obj.Name,
				Content:           models.JSONB(obj.Content),
				RelatedObjectID:   &objID,
				RelatedObjectType: &objType,
				CreatedAt:         now,
				CreatedBy:         operator,
				UpdatedAt:         now,
				UpdatedBy:         operator,
			}
			if createErr := s.db.WithContext(ctx).Create(&m).Error; createErr != nil {
				failedCount++
				collectErrs = append(collectErrs, fmt.Sprintf("写入元数据 %s:%s 失败: %v", obj.ObjectKind, obj.ObjectID, createErr))
				continue
			}
			createdCount++

		case err != nil:
			failedCount++
			collectErrs = append(collectErrs, fmt.Sprintf("查询元数据 %s:%s 失败: %v", obj.ObjectKind, obj.ObjectID, err))

		default:
			merged := mergeTechnicalContent(existing.Content, obj.Content)
			updates := map[string]any{
				"content":    models.JSONB(merged),
				"updated_at": now,
				"updated_by": operator,
			}
			if updateErr := s.db.WithContext(ctx).Model(&models.Metadata{}).Where("id = ?", existing.ID).Updates(updates).Error; updateErr != nil {
				failedCount++
				collectErrs = append(collectErrs, fmt.Sprintf("更新元数据 %s:%s 失败: %v", obj.ObjectKind, obj.ObjectID, updateErr))
				continue
			}
			updatedCount++
		}
	}

	lineageCreated, lineageDeleted, lineageErr := s.rebuildLineage(ctx, operator)
	if lineageErr != nil {
		collectErrs = append(collectErrs, fmt.Sprintf("重建血缘失败: %v", lineageErr))
	}

	finished := time.Now()
	status := "success"
	var errMsgPtr *string
	if len(collectErrs) > 0 || failedCount > 0 {
		status = "failed"
		joined := strings.Join(collectErrs, "; ")
		if len(joined) > 2000 {
			joined = joined[:2000]
		}
		errMsgPtr = &joined
	}

	logRecord.Status = status
	logRecord.Total = total
	logRecord.CreatedCount = createdCount
	logRecord.UpdatedCount = updatedCount
	logRecord.FailedCount = failedCount
	logRecord.LineageCreated = lineageCreated
	logRecord.LineageDeleted = lineageDeleted
	logRecord.ErrorMessage = errMsgPtr
	logRecord.FinishedAt = &finished

	_ = s.db.WithContext(ctx).Model(&models.MetadataCollectLog{}).Where("id = ?", logRecord.ID).Updates(map[string]any{
		"status":          logRecord.Status,
		"total":           logRecord.Total,
		"created_count":   logRecord.CreatedCount,
		"updated_count":   logRecord.UpdatedCount,
		"failed_count":    logRecord.FailedCount,
		"lineage_created": logRecord.LineageCreated,
		"lineage_deleted": logRecord.LineageDeleted,
		"error_message":   logRecord.ErrorMessage,
		"finished_at":     logRecord.FinishedAt,
	}).Error

	return &CollectMetadataResponse{
		LogID:          logRecord.ID,
		TriggerType:    logRecord.TriggerType,
		Status:         logRecord.Status,
		Total:          logRecord.Total,
		CreatedCount:   logRecord.CreatedCount,
		UpdatedCount:   logRecord.UpdatedCount,
		FailedCount:    logRecord.FailedCount,
		LineageCreated: logRecord.LineageCreated,
		LineageDeleted: logRecord.LineageDeleted,
		ErrorMessage:   logRecord.ErrorMessage,
		StartedAt:      logRecord.StartedAt,
		FinishedAt:     logRecord.FinishedAt,
	}, nil
}

func buildObjectTypeFilter(objectTypes []string) map[string]bool {
	all := map[string]bool{
		"interface":          true,
		"thematic_interface": true,
		"api_interface":      true,
		"data_source":        true,
	}
	if len(objectTypes) == 0 {
		return all
	}
	res := make(map[string]bool)
	for _, t := range objectTypes {
		t = strings.TrimSpace(t)
		if all[t] {
			res[t] = true
		}
	}
	if len(res) == 0 {
		return all
	}
	return res
}

func (s *GovernanceService) collectBasicInterfaces(ctx context.Context, schemaSvc *database.SchemaService) ([]collectedMetadataObject, error) {
	var libs []models.BasicLibrary
	if err := s.db.WithContext(ctx).Select("id, name_zh, name_en, status").Find(&libs).Error; err != nil {
		return nil, err
	}
	libMap := make(map[string]models.BasicLibrary, len(libs))
	for _, lib := range libs {
		libMap[lib.ID] = lib
	}

	type dsLite struct {
		ID   string
		Name string
		Type string
	}
	var dsRows []dsLite
	if err := s.db.WithContext(ctx).Table("data_sources").Select("id, name, type").Find(&dsRows).Error; err != nil {
		return nil, err
	}
	dsMap := make(map[string]dsLite, len(dsRows))
	for _, ds := range dsRows {
		dsMap[ds.ID] = ds
	}

	var interfaces []models.DataInterface
	if err := s.db.WithContext(ctx).
		Select("id, library_id, name_zh, name_en, type, status, is_table_created, data_source_id, table_fields_config").
		Find(&interfaces).Error; err != nil {
		return nil, err
	}

	result := make([]collectedMetadataObject, 0, len(interfaces))
	for _, itf := range interfaces {
		lib := libMap[itf.LibraryID]
		schemaName := lib.NameEn
		tableName := itf.NameEn

		content := map[string]any{
			"schema_version": 1,
			"object_kind":    "interface",
			"library": map[string]any{
				"id":      lib.ID,
				"name_zh": lib.NameZh,
				"name_en": lib.NameEn,
			},
			"interface_id":     itf.ID,
			"name_zh":          itf.NameZh,
			"name_en":          itf.NameEn,
			"interface_type":   itf.Type,
			"status":           itf.Status,
			"schema":           schemaName,
			"table":            tableName,
			"is_table_created": itf.IsTableCreated,
		}
		if itf.DataSourceID != "" {
			if ds, ok := dsMap[itf.DataSourceID]; ok {
				content["data_source"] = map[string]any{
					"id":   ds.ID,
					"name": ds.Name,
					"type": ds.Type,
				}
			}
		}

		tableExists := false
		var tableErr interface{} = nil
		var cols []map[string]any
		columnsSource := "table_fields_config"

		if itf.IsTableCreated && schemaName != "" && tableName != "" {
			exists, existErr := schemaSvc.CheckTableExists(schemaName, tableName)
			if existErr != nil {
				tableErr = existErr.Error()
			} else if exists {
				dbCols, colErr := schemaSvc.GetTableColumns(schemaName, tableName)
				if colErr == nil {
					tableExists = true
					columnsSource = "information_schema"
					cols = convertSchemaColumns(dbCols)
				} else {
					tableErr = colErr.Error()
				}
			} else {
				tableErr = "物理表不存在"
			}
		} else if !itf.IsTableCreated {
			tableErr = "物理表尚未创建"
		}

		if !tableExists {
			cols = columnsFromTableFieldsConfig(itf.TableFieldsConfig)
		}

		content["table_exists"] = tableExists
		content["table_error"] = tableErr
		content["columns"] = cols
		content["columns_source"] = columnsSource
		content["row_count"] = s.estimateRowCount(ctx, schemaName, tableName)

		result = append(result, collectedMetadataObject{
			ObjectKind: "interface",
			ObjectID:   itf.ID,
			Name:       firstNonEmpty(itf.NameZh, itf.NameEn, itf.ID),
			Content:    content,
		})
	}

	return result, nil
}

func (s *GovernanceService) collectThematicInterfaces(ctx context.Context, schemaSvc *database.SchemaService) ([]collectedMetadataObject, error) {
	var libs []models.ThematicLibrary
	if err := s.db.WithContext(ctx).
		Select("id, name_zh, name_en, category, domain, publish_status, status").
		Find(&libs).Error; err != nil {
		return nil, err
	}
	libMap := make(map[string]models.ThematicLibrary, len(libs))
	for _, lib := range libs {
		libMap[lib.ID] = lib
	}

	var interfaces []models.ThematicInterface
	if err := s.db.WithContext(ctx).
		Select("id, library_id, name_zh, name_en, type, status, is_table_created, is_view_created, table_fields_config, view_sql").
		Find(&interfaces).Error; err != nil {
		return nil, err
	}

	result := make([]collectedMetadataObject, 0, len(interfaces))
	for _, itf := range interfaces {
		lib := libMap[itf.LibraryID]
		schemaName := lib.NameEn
		tableName := itf.NameEn

		tableObjType := "none"
		if itf.IsTableCreated {
			tableObjType = "table"
		} else if itf.IsViewCreated {
			tableObjType = "view"
		}

		content := map[string]any{
			"schema_version": 1,
			"object_kind":    "thematic_interface",
			"library": map[string]any{
				"id":             lib.ID,
				"name_zh":        lib.NameZh,
				"name_en":        lib.NameEn,
				"category":       lib.Category,
				"domain":         lib.Domain,
				"publish_status": lib.PublishStatus,
			},
			"interface_id":      itf.ID,
			"name_zh":           itf.NameZh,
			"name_en":           itf.NameEn,
			"interface_type":    itf.Type,
			"status":            itf.Status,
			"schema":            schemaName,
			"table":             tableName,
			"is_table_created":  itf.IsTableCreated,
			"is_view_created":   itf.IsViewCreated,
			"table_object_type": tableObjType,
		}

		tableExists := false
		var tableErr interface{} = nil
		var cols []map[string]any
		columnsSource := "table_fields_config"

		if (itf.IsTableCreated || itf.IsViewCreated) && schemaName != "" && tableName != "" {
			var exists bool
			var existErr error
			if itf.IsViewCreated && !itf.IsTableCreated {
				exists, existErr = schemaSvc.CheckViewExists(schemaName, tableName)
			} else {
				exists, existErr = schemaSvc.CheckTableExists(schemaName, tableName)
				if existErr == nil && !exists && itf.IsViewCreated {
					exists, existErr = schemaSvc.CheckViewExists(schemaName, tableName)
				}
			}

			if existErr != nil {
				tableErr = existErr.Error()
			} else if exists {
				dbCols, colErr := schemaSvc.GetTableColumns(schemaName, tableName)
				if colErr == nil {
					tableExists = true
					columnsSource = "information_schema"
					cols = convertSchemaColumns(dbCols)
				} else {
					tableErr = colErr.Error()
				}
			} else {
				tableErr = "物理表或视图不存在"
			}
		} else {
			tableErr = "物理表尚未创建"
		}

		if !tableExists {
			cols = columnsFromTableFieldsConfig(itf.TableFieldsConfig)
		}

		content["table_exists"] = tableExists
		content["table_error"] = tableErr
		content["columns"] = cols
		content["columns_source"] = columnsSource
		content["row_count"] = s.estimateRowCount(ctx, schemaName, tableName)

		result = append(result, collectedMetadataObject{
			ObjectKind: "thematic_interface",
			ObjectID:   itf.ID,
			Name:       firstNonEmpty(itf.NameZh, itf.NameEn, itf.ID),
			Content:    content,
		})
	}

	return result, nil
}

func (s *GovernanceService) collectAPIInterfaces(ctx context.Context) ([]collectedMetadataObject, error) {
	var apps []models.ApiApplication
	if err := s.db.WithContext(ctx).Select("id, name, path, thematic_library_id, status").Find(&apps).Error; err != nil {
		return nil, err
	}
	appMap := make(map[string]models.ApiApplication, len(apps))
	for _, a := range apps {
		appMap[a.ID] = a
	}

	var thematicIfaces []models.ThematicInterface
	if err := s.db.WithContext(ctx).Select("id, name_zh, name_en").Find(&thematicIfaces).Error; err != nil {
		return nil, err
	}
	tiMap := make(map[string]models.ThematicInterface, len(thematicIfaces))
	for _, ti := range thematicIfaces {
		tiMap[ti.ID] = ti
	}

	var apiIfaces []models.ApiInterface
	if err := s.db.WithContext(ctx).
		Select("id, api_application_id, thematic_interface_id, path, status, masking_rules").
		Find(&apiIfaces).Error; err != nil {
		return nil, err
	}

	result := make([]collectedMetadataObject, 0, len(apiIfaces))
	for _, ai := range apiIfaces {
		app := appMap[ai.ApiApplicationID]
		ti := tiMap[ai.ThematicInterfaceID]

		apiURL := ""
		if app.Path != "" {
			apiURL = fmt.Sprintf("/api/v1/%s/%s", strings.Trim(app.Path, "/"), strings.Trim(ai.Path, "/"))
		} else {
			apiURL = fmt.Sprintf("/api/v1/%s", strings.Trim(ai.Path, "/"))
		}

		var maskingRules any = []any{}
		if len(ai.MaskingRules) > 0 {
			maskingRules = ai.MaskingRules
		}

		content := map[string]any{
			"schema_version": 1,
			"object_kind":    "api_interface",
			"application": map[string]any{
				"id":     app.ID,
				"name":   app.Name,
				"path":   app.Path,
				"status": app.Status,
			},
			"interface_path": ai.Path,
			"api_url":        apiURL,
			"status":         ai.Status,
			"thematic_interface": map[string]any{
				"id":      ti.ID,
				"name_zh": ti.NameZh,
				"name_en": ti.NameEn,
			},
			"masking_rules": maskingRules,
		}

		displayName := ai.Path
		if app.Name != "" && app.Path != "" {
			displayName = fmt.Sprintf("%s/%s/%s", app.Name, app.Path, ai.Path)
		} else if app.Name != "" {
			displayName = fmt.Sprintf("%s/%s", app.Name, ai.Path)
		}

		result = append(result, collectedMetadataObject{
			ObjectKind: "api_interface",
			ObjectID:   ai.ID,
			Name:       displayName,
			Content:    content,
		})
	}

	return result, nil
}

func (s *GovernanceService) collectDataSources(ctx context.Context) ([]collectedMetadataObject, error) {
	var libs []models.BasicLibrary
	if err := s.db.WithContext(ctx).Select("id, name_zh, name_en").Find(&libs).Error; err != nil {
		return nil, err
	}
	libMap := make(map[string]models.BasicLibrary, len(libs))
	for _, lib := range libs {
		libMap[lib.ID] = lib
	}

	type dsRow struct {
		ID        string
		LibraryID string
		Name      string
		Category  string
		Type      string
		Status    string
	}
	var rows []dsRow
	// 严格只读取非敏感字段，绝不读取 connection_config / params_config / script
	if err := s.db.WithContext(ctx).Table("data_sources").
		Select("id, library_id, name, category, type, status").
		Find(&rows).Error; err != nil {
		return nil, err
	}

	result := make([]collectedMetadataObject, 0, len(rows))
	for _, ds := range rows {
		lib := libMap[ds.LibraryID]
		content := map[string]any{
			"schema_version": 1,
			"object_kind":    "data_source",
			"library": map[string]any{
				"id":      lib.ID,
				"name_zh": lib.NameZh,
				"name_en": lib.NameEn,
			},
			"name":     ds.Name,
			"category": ds.Category,
			"type":     ds.Type,
			"status":   ds.Status,
		}

		result = append(result, collectedMetadataObject{
			ObjectKind: "data_source",
			ObjectID:   ds.ID,
			Name:       firstNonEmpty(ds.Name, ds.ID),
			Content:    content,
		})
	}

	return result, nil
}

func convertSchemaColumns(cols []database.ColumnDefinition) []map[string]any {
	res := make([]map[string]any, 0, len(cols))
	for _, col := range cols {
		item := map[string]any{
			"ordinal":        col.OrdinalPosition,
			"name":           col.Name,
			"data_type":      col.DataType,
			"max_length":     col.MaxLength,
			"nullable":       col.IsNullable,
			"is_primary_key": col.IsPrimaryKey,
			"default":        col.DefaultValue,
			"comment":        col.Comment,
		}
		res = append(res, item)
	}
	return res
}

func columnsFromTableFieldsConfig(cfg models.JSONB) []map[string]any {
	if len(cfg) == 0 {
		return []map[string]any{}
	}

	type fieldItem struct {
		ordinal      int
		name         string
		dataType     string
		maxLength    any
		nullable     bool
		isPrimaryKey bool
		defaultVal   any
		comment      string
	}

	parseFieldMap := func(m map[string]any, fallbackOrdinal int) (fieldItem, bool) {
		name := stringFromAny(m["name_en"])
		if name == "" {
			name = stringFromAny(m["name"])
		}
		if name == "" {
			return fieldItem{}, false
		}
		ordinal := intFromAny(m["order_num"], fallbackOrdinal)
		if ordinal == 0 {
			ordinal = intFromAny(m["ordinal"], fallbackOrdinal)
		}
		nullable := true
		if v, ok := m["is_nullable"].(bool); ok {
			nullable = v
		} else if v, ok := m["nullable"].(bool); ok {
			nullable = v
		}
		isPK, _ := m["is_primary_key"].(bool)
		comment := stringFromAny(m["description"])
		if comment == "" {
			comment = stringFromAny(m["name_zh"])
		}
		var defaultVal any = nil
		if dv, ok := m["default_value"]; ok && dv != nil && stringFromAny(dv) != "" {
			defaultVal = dv
		}
		return fieldItem{
			ordinal:      ordinal,
			name:         name,
			dataType:     stringFromAny(m["data_type"]),
			maxLength:    m["max_length"],
			nullable:     nullable,
			isPrimaryKey: isPK,
			defaultVal:   defaultVal,
			comment:      comment,
		}, true
	}

	var items []fieldItem

	// 支持 {"fields": [...]} 结构
	if rawFields, ok := cfg["fields"]; ok {
		if arr, ok := rawFields.([]any); ok {
			for idx, raw := range arr {
				if m, ok := raw.(map[string]any); ok {
					if f, valid := parseFieldMap(m, idx+1); valid {
						items = append(items, f)
					}
				}
			}
		}
	}

	// 支持 {"field_0": {...}, "field_1": {...}} 结构
	if len(items) == 0 {
		idx := 1
		for _, v := range cfg {
			if m, ok := v.(map[string]any); ok {
				if f, valid := parseFieldMap(m, idx); valid {
					items = append(items, f)
					idx++
				}
			}
		}
	}

	sort.SliceStable(items, func(i, j int) bool {
		if items[i].ordinal != items[j].ordinal {
			return items[i].ordinal < items[j].ordinal
		}
		return items[i].name < items[j].name
	})

	res := make([]map[string]any, 0, len(items))
	for i, f := range items {
		ord := f.ordinal
		if ord <= 0 {
			ord = i + 1
		}
		res = append(res, map[string]any{
			"ordinal":        ord,
			"name":           f.name,
			"data_type":      f.dataType,
			"max_length":     f.maxLength,
			"nullable":       f.nullable,
			"is_primary_key": f.isPrimaryKey,
			"default":        f.defaultVal,
			"comment":        f.comment,
		})
	}
	return res
}

func (s *GovernanceService) estimateRowCount(ctx context.Context, schemaName, tableName string) int64 {
	if schemaName == "" || tableName == "" {
		return -1
	}
	var count int64 = -1
	err := s.db.WithContext(ctx).Raw(
		`SELECT COALESCE(c.reltuples::bigint, -1)
		 FROM pg_class c
		 JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname = ? AND c.relname = ?
		 LIMIT 1`,
		schemaName, tableName,
	).Scan(&count).Error
	if err != nil {
		return -1
	}
	return count
}

// mergeTechnicalContent 保留旧 content 中的 custom 字段，并用新采集的技术字段覆盖
func mergeTechnicalContent(oldContent models.JSONB, fresh map[string]any) map[string]any {
	merged := make(map[string]any, len(oldContent)+len(fresh)+1)
	for k, v := range oldContent {
		merged[k] = v
	}
	for k, v := range fresh {
		if k == "custom" {
			continue
		}
		merged[k] = v
	}
	if _, ok := merged["custom"]; !ok {
		merged["custom"] = map[string]any{}
	}
	return merged
}

func (s *GovernanceService) rebuildLineage(ctx context.Context, operator string) (int, int, error) {
	tx := s.db.WithContext(ctx).Begin()
	if tx.Error != nil {
		return 0, 0, tx.Error
	}

	delRes := tx.Exec("DELETE FROM data_lineages WHERE created_by = 'system' OR description LIKE 'auto:%'")
	if delRes.Error != nil {
		tx.Rollback()
		return 0, 0, delRes.Error
	}
	deleted := int(delRes.RowsAffected)

	edgeMap := make(map[string]lineageEdgeKey)
	addEdge := func(srcType, srcID, dstType, dstID, relType, desc string) {
		if srcID == "" || dstID == "" || srcType == "" || dstType == "" {
			return
		}
		id := deterministicLineageID(srcType, srcID, dstType, dstID, relType)
		if _, exists := edgeMap[id]; !exists {
			edgeMap[id] = lineageEdgeKey{
				SourceID:     srcID,
				SourceType:   srcType,
				TargetID:     dstID,
				TargetType:   dstType,
				RelationType: relType,
				Description:  desc,
			}
		}
	}

	// 1. data_source -> interface
	var dataInterfaces []models.DataInterface
	if err := tx.Select("id, data_source_id").
		Where("data_source_id IS NOT NULL AND data_source_id <> ''").
		Find(&dataInterfaces).Error; err != nil {
		tx.Rollback()
		return 0, deleted, err
	}
	for _, di := range dataInterfaces {
		addEdge("data_source", di.DataSourceID, "interface", di.ID, "direct", "auto: interface.data_source_id")
	}

	// 2. interface -> thematic_interface (来自 thematic_sync_tasks.source_libraries)
	var syncTasks []models.ThematicSyncTask
	if err := tx.Select("id, task_name, thematic_interface_id, source_libraries").Find(&syncTasks).Error; err != nil {
		tx.Rollback()
		return 0, deleted, err
	}
	for _, task := range syncTasks {
		if task.ThematicInterfaceID == "" || len(task.SourceLibraries) == 0 {
			continue
		}
		for _, srcLibRaw := range task.SourceLibraries {
			srcLibMap, ok := srcLibRaw.(map[string]any)
			if !ok {
				continue
			}
			if enabled, hasEnabled := srcLibMap["enabled"].(bool); hasEnabled && !enabled {
				continue
			}
			ifacesRaw, ok := srcLibMap["interfaces"].([]any)
			if !ok {
				continue
			}
			for _, itfRaw := range ifacesRaw {
				itfMap, ok := itfRaw.(map[string]any)
				if !ok {
					continue
				}
				itfID := stringFromAny(itfMap["interface_id"])
				if itfID != "" {
					addEdge("interface", itfID, "thematic_interface", task.ThematicInterfaceID, "transformed", "auto: "+task.TaskName)
				}
			}
		}
	}

	// 3. thematic_interface -> api_interface
	var apiIfaces []models.ApiInterface
	if err := tx.Select("id, thematic_interface_id").
		Where("thematic_interface_id IS NOT NULL AND thematic_interface_id <> ''").
		Find(&apiIfaces).Error; err != nil {
		tx.Rollback()
		return 0, deleted, err
	}
	for _, ai := range apiIfaces {
		addEdge("thematic_interface", ai.ThematicInterfaceID, "api_interface", ai.ID, "direct", "auto: api_interface")
	}

	now := time.Now()
	edges := make([]models.DataLineage, 0, len(edgeMap))
	for id, ek := range edgeMap {
		edges = append(edges, models.DataLineage{
			ID:               id,
			SourceObjectID:   ek.SourceID,
			SourceObjectType: ek.SourceType,
			TargetObjectID:   ek.TargetID,
			TargetObjectType: ek.TargetType,
			RelationType:     ek.RelationType,
			Confidence:       1.0,
			IsActive:         true,
			Description:      ek.Description,
			CreatedBy:        "system",
			UpdatedBy:        operator,
			CreatedAt:        now,
			UpdatedAt:        now,
		})
	}

	if len(edges) > 0 {
		if err := tx.Omit("DeletedAt").Create(&edges).Error; err != nil {
			tx.Rollback()
			return 0, deleted, err
		}
	}

	if err := tx.Commit().Error; err != nil {
		return 0, deleted, err
	}

	return len(edges), deleted, nil
}

func deterministicLineageID(srcType, srcID, dstType, dstID, relType string) string {
	raw := fmt.Sprintf("%s:%s>%s:%s:%s", srcType, srcID, dstType, dstID, relType)
	sum := md5.Sum([]byte(raw))
	return "auto_" + hex.EncodeToString(sum[:])
}

// GetMetadataStats 获取元数据统计信息及最近一次采集日志
func (s *GovernanceService) GetMetadataStats() (*MetadataStatsResponse, error) {
	var total int64
	if err := s.db.Model(&models.Metadata{}).Count(&total).Error; err != nil {
		return nil, err
	}

	type countRow struct {
		Key   string
		Count int64
	}

	byType := map[string]int64{
		"technical":  0,
		"business":   0,
		"management": 0,
	}
	var typeRows []countRow
	if err := s.db.Model(&models.Metadata{}).
		Select("type AS key, count(*) AS count").
		Group("type").
		Scan(&typeRows).Error; err != nil {
		return nil, err
	}
	for _, row := range typeRows {
		if row.Key != "" {
			byType[row.Key] = row.Count
		}
	}

	byObjectType := map[string]int64{
		"interface":          0,
		"thematic_interface": 0,
		"api_interface":      0,
		"data_source":        0,
	}
	var objRows []countRow
	if err := s.db.Model(&models.Metadata{}).
		Select("COALESCE(related_object_type, '') AS key, count(*) AS count").
		Where("related_object_type IS NOT NULL AND related_object_type <> ''").
		Group("related_object_type").
		Scan(&objRows).Error; err != nil {
		return nil, err
	}
	for _, row := range objRows {
		if row.Key != "" {
			byObjectType[row.Key] = row.Count
		}
	}

	var lastCollect models.MetadataCollectLog
	var lastCollectPtr interface{} = nil
	if err := s.db.Order("started_at DESC").First(&lastCollect).Error; err == nil {
		lastCollectPtr = &lastCollect
	}

	return &MetadataStatsResponse{
		Total:        total,
		ByType:       byType,
		ByObjectType: byObjectType,
		LastCollect:  lastCollectPtr,
	}, nil
}

// GetMetadataCollectLogs 分页获取元数据采集日志
func (s *GovernanceService) GetMetadataCollectLogs(page, size int) ([]models.MetadataCollectLog, int64, error) {
	if page <= 0 {
		page = 1
	}
	if size <= 0 {
		size = 10
	}
	if size > 100 {
		size = 100
	}

	var total int64
	query := s.db.Model(&models.MetadataCollectLog{})
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	var logs []models.MetadataCollectLog
	offset := (page - 1) * size
	if err := query.Order("started_at DESC").Offset(offset).Limit(size).Find(&logs).Error; err != nil {
		return nil, 0, err
	}
	if logs == nil {
		logs = []models.MetadataCollectLog{}
	}
	return logs, total, nil
}

// StartMetadataCollectScheduler 启动每日定时元数据采集（02:30），若无采集记录则 1 分钟后首次采集
func (s *GovernanceService) StartMetadataCollectScheduler() {
	metadataSchedulerOnce.Do(func() {
		metadataCron = cron.New(cron.WithSeconds(), cron.WithLocation(time.Local))
		_, err := metadataCron.AddFunc("0 30 2 * * *", func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			slog.Info("开始执行定时元数据自动采集")
			if _, err := s.CollectMetadata(ctx, nil, "system", "auto"); err != nil {
				slog.Warn("定时元数据自动采集未完成", "error", err)
			}
		})
		if err != nil {
			slog.Error("注册元数据定时采集 cron 失败", "error", err)
		} else {
			metadataCron.Start()
			slog.Info("元数据定时采集调度器已启动", "cron", "0 30 2 * * *")
		}

		// 若尚未有任何采集记录，启动 1 分钟后执行一次初始采集
		go func() {
			var count int64
			if err := s.db.Model(&models.MetadataCollectLog{}).Count(&count).Error; err == nil && count == 0 {
				time.Sleep(1 * time.Minute)
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
				defer cancel()
				slog.Info("检测到尚无元数据采集记录，执行首次自动采集")
				if _, err := s.CollectMetadata(ctx, nil, "system", "auto"); err != nil {
					slog.Warn("首次元数据自动采集失败", "error", err)
				}
			}
		}()
	})
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func stringFromAny(v any) string {
	if v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	default:
		b, err := json.Marshal(t)
		if err != nil {
			return fmt.Sprintf("%v", t)
		}
		s := string(b)
		if s == "null" {
			return ""
		}
		return strings.Trim(s, `"`)
	}
}

func intFromAny(v any, fallback int) int {
	if v == nil {
		return fallback
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return fallback
	}
}
