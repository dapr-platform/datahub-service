package backup

import (
	"datahub-service/service/models"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

var (
	ErrBackupConfigNotFound = errors.New("备份策略不存在")
	ErrBackupRecordNotFound = errors.New("备份记录不存在")
	ErrBackupConflict       = errors.New("备份状态冲突")
	ErrBackupValidation     = errors.New("备份参数校验失败")
)

var timeHHMMRegex = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

// BackupConfigRequest 新建/修改备份策略请求
type BackupConfigRequest struct {
	Name            string                 `json:"name"`
	Type            string                 `json:"type"`
	ObjectType      string                 `json:"object_type"`
	ObjectID        string                 `json:"object_id"`
	Strategy        map[string]interface{} `json:"strategy"`
	StorageLocation string                 `json:"storage_location"`
	IsEnabled       *bool                  `json:"is_enabled"`
}

// BackupConfigItem 备份策略列表项（含最近运行摘要）
type BackupConfigItem struct {
	ID               string       `json:"id"`
	Name             string       `json:"name"`
	Type             string       `json:"type"`
	ObjectType       string       `json:"object_type"`
	ObjectID         string       `json:"object_id"`
	Strategy         models.JSONB `json:"strategy"`
	StorageLocation  string       `json:"storage_location"`
	IsEnabled        bool         `json:"is_enabled"`
	CreatedAt        time.Time    `json:"created_at"`
	CreatedBy        string       `json:"created_by"`
	UpdatedAt        time.Time    `json:"updated_at"`
	UpdatedBy        string       `json:"updated_by"`
	LastSuccessAt    *time.Time   `json:"last_success_at"`
	LastRecordStatus *string      `json:"last_record_status"`
	LastRecordAt     *time.Time   `json:"last_record_at"`
}

// BackupRecordItem 备份记录项
type BackupRecordItem struct {
	ID             string     `json:"id"`
	BackupConfigID string     `json:"backup_config_id"`
	ConfigName     string     `json:"config_name"`
	BackupType     *string    `json:"backup_type"`
	TriggerType    *string    `json:"trigger_type"`
	TriggeredBy    *string    `json:"triggered_by"`
	Status         string     `json:"status"`
	StartTime      time.Time  `json:"start_time"`
	EndTime        *time.Time `json:"end_time"`
	DurationMs     *int64     `json:"duration_ms"`
	BackupSize     *int64     `json:"backup_size"`
	FilePath       *string    `json:"file_path"`
	ErrorMessage   *string    `json:"error_message"`
	CreatedBy      string     `json:"created_by"`
}

// BackupRecordListResponse 备份记录分页响应
type BackupRecordListResponse struct {
	List  []BackupRecordItem `json:"list"`
	Total int64              `json:"total"`
	Page  int                `json:"page"`
	Size  int                `json:"size"`
}

// BackupRecordFilter 备份记录查询条件
type BackupRecordFilter struct {
	Page       int
	Size       int
	ConfigID   string
	Status     string
	BackupType string
	StartDate  string
	EndDate    string
}

// TriggerBackupRequest 手动触发备份请求
type TriggerBackupRequest struct {
	ConfigID string `json:"config_id"`
}

// BackupOverviewRunner 执行器心跳摘要
type BackupOverviewRunner struct {
	ID              string     `json:"id"`
	Hostname        string     `json:"hostname"`
	Version         string     `json:"version"`
	LastHeartbeatAt *time.Time `json:"last_heartbeat_at"`
	Online          bool       `json:"online"`
	LastError       *string    `json:"last_error"`
}

// BackupOverviewConfigs 策略数量摘要
type BackupOverviewConfigs struct {
	Total   int64 `json:"total"`
	Enabled int64 `json:"enabled"`
}

// BackupOverviewRecordSummary 最近成功/失败备份摘要
type BackupOverviewRecordSummary struct {
	ID           string     `json:"id"`
	BackupType   *string    `json:"backup_type"`
	StartTime    time.Time  `json:"start_time"`
	EndTime      *time.Time `json:"end_time"`
	BackupSize   *int64     `json:"backup_size,omitempty"`
	FilePath     *string    `json:"file_path,omitempty"`
	ErrorMessage *string    `json:"error_message,omitempty"`
}

// BackupOverviewRecent24h 近 24 小时统计
type BackupOverviewRecent24h struct {
	Success int64 `json:"success"`
	Failed  int64 `json:"failed"`
}

// BackupOverviewResponse 备份总览响应
type BackupOverviewResponse struct {
	Runner           BackupOverviewRunner         `json:"runner"`
	DBSizeBytes      int64                        `json:"db_size_bytes"`
	Configs          BackupOverviewConfigs        `json:"configs"`
	LastSuccess      *BackupOverviewRecordSummary `json:"last_success"`
	LastFailed       *BackupOverviewRecordSummary `json:"last_failed"`
	PendingOrRunning int64                        `json:"pending_or_running"`
	Recent24h        BackupOverviewRecent24h      `json:"recent_24h"`
}

// BackupService 备份管理服务
type BackupService struct {
	db *gorm.DB
}

// NewBackupService 创建备份管理服务实例
func NewBackupService(db *gorm.DB) *BackupService {
	return &BackupService{db: db}
}

// DefaultStorageLocation 返回备份类型的默认存储目录
func DefaultStorageLocation(backupType string) string {
	switch backupType {
	case "full":
		return "/data/db_backup/datahubdb/full"
	case "base":
		return "/data/db_backup/datahubdb/base"
	case "incremental":
		return "/data/db_backup/datahubdb/wal"
	default:
		return "/data/db_backup/datahubdb/full"
	}
}

// ValidateStrategy 校验备份策略 jsonb 结构
func ValidateStrategy(backupType string, strategy map[string]interface{}) error {
	if strategy == nil {
		return fmt.Errorf("%w: strategy 不能为空", ErrBackupValidation)
	}

	rawSched, ok := strategy["schedule"]
	if !ok {
		return fmt.Errorf("%w: strategy.schedule 不能为空", ErrBackupValidation)
	}
	sched, ok := rawSched.(map[string]interface{})
	if !ok {
		return fmt.Errorf("%w: strategy.schedule 格式错误", ErrBackupValidation)
	}

	kind, _ := sched["kind"].(string)
	switch kind {
	case "hourly":
		minVal, exists := toIntValue(sched["minute"])
		if !exists || minVal < 0 || minVal > 59 {
			return fmt.Errorf("%w: hourly 策略的 minute 必须为 0~59 的整数", ErrBackupValidation)
		}
	case "daily":
		tm, _ := sched["time"].(string)
		if !timeHHMMRegex.MatchString(tm) {
			return fmt.Errorf("%w: daily 策略的 time 必须为 HH:mm 格式", ErrBackupValidation)
		}
	case "weekly":
		wd, exists := toIntValue(sched["weekday"])
		if !exists || wd < 1 || wd > 7 {
			return fmt.Errorf("%w: weekly 策略的 weekday 必须为 1~7 的整数", ErrBackupValidation)
		}
		tm, _ := sched["time"].(string)
		if !timeHHMMRegex.MatchString(tm) {
			return fmt.Errorf("%w: weekly 策略的 time 必须为 HH:mm 格式", ErrBackupValidation)
		}
	default:
		return fmt.Errorf("%w: schedule.kind 必须是 hourly / daily / weekly", ErrBackupValidation)
	}

	retention, exists := toIntValue(strategy["retention_days"])
	if !exists || retention < 1 || retention > 365 {
		return fmt.Errorf("%w: retention_days 必须为 1~365 的整数", ErrBackupValidation)
	}

	if ts, hasTimeout := strategy["timeout_seconds"]; hasTimeout && ts != nil {
		timeoutVal, ok := toIntValue(ts)
		if !ok || timeoutVal < 60 || timeoutVal > 86400 {
			return fmt.Errorf("%w: timeout_seconds 必须为 60~86400 的整数", ErrBackupValidation)
		}
	}

	_ = backupType
	return nil
}

// SeedDefaultConfigs 若 backup_configs 为空则写入 3 条默认种子策略
func (s *BackupService) SeedDefaultConfigs() error {
	var count int64
	if err := s.db.Model(&models.BackupConfig{}).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return nil
	}

	now := time.Now()
	seeds := []models.BackupConfig{
		{
			ID:         "b0000000-0000-4000-8000-000000000001",
			Name:       "数据底座库-每日全量备份",
			Type:       "full",
			ObjectType: "database",
			ObjectID:   "postgres",
			Strategy: models.JSONB{
				"schedule":        map[string]interface{}{"kind": "daily", "time": "02:00"},
				"retention_days":  14,
				"compress":        true,
				"timeout_seconds": 3600,
			},
			StorageLocation: "/data/db_backup/datahubdb/full",
			IsEnabled:       true,
			CreatedAt:       now,
			CreatedBy:       "system",
			UpdatedAt:       now,
			UpdatedBy:       "system",
		},
		{
			ID:         "b0000000-0000-4000-8000-000000000002",
			Name:       "数据底座库-每周基线备份",
			Type:       "base",
			ObjectType: "database",
			ObjectID:   "postgres",
			Strategy: models.JSONB{
				"schedule":        map[string]interface{}{"kind": "weekly", "weekday": 7, "time": "01:00"},
				"retention_days":  28,
				"timeout_seconds": 7200,
			},
			StorageLocation: "/data/db_backup/datahubdb/base",
			IsEnabled:       true,
			CreatedAt:       now,
			CreatedBy:       "system",
			UpdatedAt:       now,
			UpdatedBy:       "system",
		},
		{
			ID:         "b0000000-0000-4000-8000-000000000003",
			Name:       "数据底座库-增量WAL归档",
			Type:       "incremental",
			ObjectType: "database",
			ObjectID:   "postgres",
			Strategy: models.JSONB{
				"schedule":       map[string]interface{}{"kind": "daily", "time": "23:55"},
				"retention_days": 7,
			},
			StorageLocation: "/data/db_backup/datahubdb/wal",
			IsEnabled:       true,
			CreatedAt:       now,
			CreatedBy:       "system",
			UpdatedAt:       now,
			UpdatedBy:       "system",
		},
	}

	for _, seed := range seeds {
		var existing int64
		if err := s.db.Model(&models.BackupConfig{}).Where("id = ?", seed.ID).Count(&existing).Error; err == nil && existing == 0 {
			if err := s.db.Create(&seed).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

// ListConfigs 获取备份策略列表及最近运行摘要
func (s *BackupService) ListConfigs() ([]BackupConfigItem, error) {
	var configs []models.BackupConfig
	if err := s.db.Order("created_at ASC").Find(&configs).Error; err != nil {
		return nil, err
	}

	items := make([]BackupConfigItem, 0, len(configs))
	for _, cfg := range configs {
		item := BackupConfigItem{
			ID:              cfg.ID,
			Name:            cfg.Name,
			Type:            cfg.Type,
			ObjectType:      cfg.ObjectType,
			ObjectID:        cfg.ObjectID,
			Strategy:        cfg.Strategy,
			StorageLocation: cfg.StorageLocation,
			IsEnabled:       cfg.IsEnabled,
			CreatedAt:       cfg.CreatedAt,
			CreatedBy:       cfg.CreatedBy,
			UpdatedAt:       cfg.UpdatedAt,
			UpdatedBy:       cfg.UpdatedBy,
		}

		var lastRec models.BackupRecord
		if err := s.db.Where("backup_config_id = ?", cfg.ID).Order("start_time DESC").First(&lastRec).Error; err == nil {
			status := lastRec.Status
			start := lastRec.StartTime
			item.LastRecordStatus = &status
			item.LastRecordAt = &start
		}

		var lastSuccess models.BackupRecord
		if err := s.db.Where("backup_config_id = ? AND status = ?", cfg.ID, "success").Order("start_time DESC").First(&lastSuccess).Error; err == nil {
			t := lastSuccess.StartTime
			if lastSuccess.EndTime != nil {
				t = *lastSuccess.EndTime
			}
			item.LastSuccessAt = &t
		}

		items = append(items, item)
	}

	return items, nil
}

// CreateConfig 新建备份策略
func (s *BackupService) CreateConfig(req *BackupConfigRequest, operator string) (*BackupConfigItem, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > 100 {
		return nil, fmt.Errorf("%w: 策略名称必填且长度不能超过100个字符", ErrBackupValidation)
	}
	if !isValidBackupType(req.Type) {
		return nil, fmt.Errorf("%w: 备份类型必须是 full / base / incremental", ErrBackupValidation)
	}
	objectType := strings.TrimSpace(req.ObjectType)
	if objectType == "" {
		objectType = "database"
	}
	if objectType != "database" {
		return nil, fmt.Errorf("%w: object_type 必须为 database", ErrBackupValidation)
	}
	objectID := strings.TrimSpace(req.ObjectID)
	if objectID == "" {
		objectID = "postgres"
	}

	if err := ValidateStrategy(req.Type, req.Strategy); err != nil {
		return nil, err
	}

	isEnabled := true
	if req.IsEnabled != nil {
		isEnabled = *req.IsEnabled
	}

	if req.Type == "incremental" && isEnabled {
		var cnt int64
		if err := s.db.Model(&models.BackupConfig{}).
			Where("type = ? AND is_enabled = ?", "incremental", true).
			Count(&cnt).Error; err != nil {
			return nil, err
		}
		if cnt > 0 {
			return nil, fmt.Errorf("%w: 已存在启用的增量(WAL)策略，请先停用或改为编辑原策略", ErrBackupConflict)
		}
	}

	storageLocation := strings.TrimSpace(req.StorageLocation)
	if storageLocation == "" {
		storageLocation = DefaultStorageLocation(req.Type)
	}

	if operator == "" {
		operator = "system"
	}
	now := time.Now()

	cfg := &models.BackupConfig{
		ID:              uuid.NewString(),
		Name:            name,
		Type:            req.Type,
		ObjectType:      objectType,
		ObjectID:        objectID,
		Strategy:        models.JSONB(req.Strategy),
		StorageLocation: storageLocation,
		IsEnabled:       isEnabled,
		CreatedAt:       now,
		CreatedBy:       operator,
		UpdatedAt:       now,
		UpdatedBy:       operator,
	}

	if err := s.db.Create(cfg).Error; err != nil {
		return nil, err
	}
	if !isEnabled {
		if err := s.db.Model(cfg).Update("is_enabled", false).Error; err != nil {
			return nil, err
		}
		cfg.IsEnabled = false
	}

	return &BackupConfigItem{
		ID:              cfg.ID,
		Name:            cfg.Name,
		Type:            cfg.Type,
		ObjectType:      cfg.ObjectType,
		ObjectID:        cfg.ObjectID,
		Strategy:        cfg.Strategy,
		StorageLocation: cfg.StorageLocation,
		IsEnabled:       cfg.IsEnabled,
		CreatedAt:       cfg.CreatedAt,
		CreatedBy:       cfg.CreatedBy,
		UpdatedAt:       cfg.UpdatedAt,
		UpdatedBy:       cfg.UpdatedBy,
	}, nil
}

// UpdateConfig 修改备份策略
func (s *BackupService) UpdateConfig(id string, req *BackupConfigRequest, operator string) (*BackupConfigItem, error) {
	var cfg models.BackupConfig
	if err := s.db.First(&cfg, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrBackupConfigNotFound
		}
		return nil, err
	}

	hasChange := false
	if req.Name != "" {
		name := strings.TrimSpace(req.Name)
		if name == "" || utf8.RuneCountInString(name) > 100 {
			return nil, fmt.Errorf("%w: 策略名称不能为空且长度不能超过100个字符", ErrBackupValidation)
		}
		cfg.Name = name
		hasChange = true
	}
	if req.Type != "" {
		if !isValidBackupType(req.Type) {
			return nil, fmt.Errorf("%w: 备份类型必须是 full / base / incremental", ErrBackupValidation)
		}
		cfg.Type = req.Type
		hasChange = true
	}
	if req.ObjectType != "" {
		if req.ObjectType != "database" {
			return nil, fmt.Errorf("%w: object_type 必须为 database", ErrBackupValidation)
		}
		cfg.ObjectType = req.ObjectType
		hasChange = true
	}
	if req.ObjectID != "" {
		cfg.ObjectID = strings.TrimSpace(req.ObjectID)
		hasChange = true
	}
	if req.Strategy != nil {
		if err := ValidateStrategy(cfg.Type, req.Strategy); err != nil {
			return nil, err
		}
		cfg.Strategy = models.JSONB(req.Strategy)
		hasChange = true
	}
	if req.StorageLocation != "" {
		cfg.StorageLocation = strings.TrimSpace(req.StorageLocation)
		hasChange = true
	}
	if req.IsEnabled != nil {
		cfg.IsEnabled = *req.IsEnabled
		hasChange = true
	}

	if !hasChange {
		return nil, fmt.Errorf("%w: 请至少提供一个修改字段", ErrBackupValidation)
	}

	if cfg.Type == "incremental" && cfg.IsEnabled {
		var cnt int64
		if err := s.db.Model(&models.BackupConfig{}).
			Where("type = ? AND is_enabled = ? AND id <> ?", "incremental", true, cfg.ID).
			Count(&cnt).Error; err != nil {
			return nil, err
		}
		if cnt > 0 {
			return nil, fmt.Errorf("%w: 已存在启用的增量(WAL)策略，请先停用或改为编辑原策略", ErrBackupConflict)
		}
	}

	if operator == "" {
		operator = "system"
	}
	cfg.UpdatedAt = time.Now()
	cfg.UpdatedBy = operator

	if err := s.db.Save(&cfg).Error; err != nil {
		return nil, err
	}

	return &BackupConfigItem{
		ID:              cfg.ID,
		Name:            cfg.Name,
		Type:            cfg.Type,
		ObjectType:      cfg.ObjectType,
		ObjectID:        cfg.ObjectID,
		Strategy:        cfg.Strategy,
		StorageLocation: cfg.StorageLocation,
		IsEnabled:       cfg.IsEnabled,
		CreatedAt:       cfg.CreatedAt,
		CreatedBy:       cfg.CreatedBy,
		UpdatedAt:       cfg.UpdatedAt,
		UpdatedBy:       cfg.UpdatedBy,
	}, nil
}

// DeleteConfig 删除备份策略（保留历史记录）
func (s *BackupService) DeleteConfig(id string) error {
	var cfg models.BackupConfig
	if err := s.db.First(&cfg, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrBackupConfigNotFound
		}
		return err
	}

	var activeCount int64
	if err := s.db.Model(&models.BackupRecord{}).
		Where("backup_config_id = ? AND status IN ?", id, []string{"pending", "running"}).
		Count(&activeCount).Error; err != nil {
		return err
	}
	if activeCount > 0 {
		return fmt.Errorf("%w: 存在待执行/执行中的备份记录，暂不能删除", ErrBackupConflict)
	}

	return s.db.Delete(&models.BackupConfig{}, "id = ?", id).Error
}

// ListRecords 分页查询备份记录
func (s *BackupService) ListRecords(filter BackupRecordFilter) (*BackupRecordListResponse, error) {
	page := filter.Page
	if page <= 0 {
		page = 1
	}
	size := filter.Size
	if size <= 0 {
		size = 10
	}
	if size > 100 {
		size = 100
	}

	query := s.db.Model(&models.BackupRecord{})

	if filter.ConfigID != "" {
		query = query.Where("backup_config_id = ?", filter.ConfigID)
	}
	if filter.Status != "" {
		query = query.Where("status = ?", filter.Status)
	}
	if filter.BackupType != "" {
		query = query.Where("backup_type = ?", filter.BackupType)
	}

	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		loc = time.Local
	}
	if filter.StartDate != "" {
		if t, parseErr := time.ParseInLocation("2006-01-02", filter.StartDate, loc); parseErr == nil {
			query = query.Where("start_time >= ?", t)
		}
	}
	if filter.EndDate != "" {
		if t, parseErr := time.ParseInLocation("2006-01-02", filter.EndDate, loc); parseErr == nil {
			query = query.Where("start_time < ?", t.Add(24*time.Hour))
		}
	}

	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, err
	}

	var records []models.BackupRecord
	offset := (page - 1) * size
	if err := query.Order("start_time DESC").Offset(offset).Limit(size).Find(&records).Error; err != nil {
		return nil, err
	}

	configNames := s.loadConfigNameMap()
	list := make([]BackupRecordItem, 0, len(records))
	for _, rec := range records {
		list = append(list, toBackupRecordItem(rec, configNames[rec.BackupConfigID]))
	}

	return &BackupRecordListResponse{
		List:  list,
		Total: total,
		Page:  page,
		Size:  size,
	}, nil
}

// GetRecord 获取单条备份记录详情
func (s *BackupService) GetRecord(id string) (*BackupRecordItem, error) {
	var rec models.BackupRecord
	if err := s.db.First(&rec, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrBackupRecordNotFound
		}
		return nil, err
	}

	var cfgName string
	var cfg models.BackupConfig
	if err := s.db.Select("name").First(&cfg, "id = ?", rec.BackupConfigID).Error; err == nil {
		cfgName = cfg.Name
	}

	item := toBackupRecordItem(rec, cfgName)
	return &item, nil
}

// TriggerBackup 手动触发一次备份（插入 pending 记录由宿主机 runner 异步执行）
func (s *BackupService) TriggerBackup(configID, operator string) (*BackupRecordItem, error) {
	var cfg models.BackupConfig
	if err := s.db.First(&cfg, "id = ?", configID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrBackupConfigNotFound
		}
		return nil, err
	}

	var activeCount int64
	if err := s.db.Model(&models.BackupRecord{}).
		Where("backup_config_id = ? AND status IN ?", configID, []string{"pending", "running"}).
		Count(&activeCount).Error; err != nil {
		return nil, err
	}
	if activeCount > 0 {
		return nil, fmt.Errorf("%w: 该策略已有待执行或执行中的备份任务，请稍候", ErrBackupConflict)
	}

	if operator == "" {
		operator = "system"
	}
	backupType := cfg.Type
	triggerType := "manual"
	triggeredBy := operator
	now := time.Now()

	rec := &models.BackupRecord{
		ID:             uuid.NewString(),
		BackupConfigID: cfg.ID,
		StartTime:      now,
		Status:         "pending",
		CreatedBy:      operator,
		BackupType:     &backupType,
		TriggerType:    &triggerType,
		TriggeredBy:    &triggeredBy,
	}

	if err := s.db.Create(rec).Error; err != nil {
		return nil, err
	}

	item := toBackupRecordItem(*rec, cfg.Name)
	return &item, nil
}

// GetOverview 获取备份总览（执行器心跳、库大小、统计）
func (s *BackupService) GetOverview() (*BackupOverviewResponse, error) {
	runner := BackupOverviewRunner{
		ID:       "mh2",
		Hostname: "mh2",
		Online:   false,
	}
	var hb models.BackupRunnerHeartbeat
	if err := s.db.First(&hb, "id = ?", "mh2").Error; err == nil {
		lastAt := hb.LastHeartbeatAt
		runner.ID = hb.ID
		runner.Hostname = hb.Hostname
		runner.Version = hb.Version
		runner.LastHeartbeatAt = &lastAt
		runner.LastError = hb.LastError
		runner.Online = time.Since(hb.LastHeartbeatAt) <= 120*time.Second
	}

	var dbSize int64
	_ = s.db.Raw("SELECT pg_database_size(current_database())").Scan(&dbSize).Error

	var totalConfigs, enabledConfigs int64
	if err := s.db.Model(&models.BackupConfig{}).Count(&totalConfigs).Error; err != nil {
		return nil, err
	}
	if err := s.db.Model(&models.BackupConfig{}).Where("is_enabled = ?", true).Count(&enabledConfigs).Error; err != nil {
		return nil, err
	}

	var lastSuccessPtr *BackupOverviewRecordSummary
	var lastSuccessRec models.BackupRecord
	if err := s.db.Where("status = ?", "success").Order("start_time DESC").First(&lastSuccessRec).Error; err == nil {
		lastSuccessPtr = &BackupOverviewRecordSummary{
			ID:         lastSuccessRec.ID,
			BackupType: lastSuccessRec.BackupType,
			StartTime:  lastSuccessRec.StartTime,
			EndTime:    lastSuccessRec.EndTime,
			BackupSize: lastSuccessRec.BackupSize,
			FilePath:   lastSuccessRec.FilePath,
		}
	}

	var lastFailedPtr *BackupOverviewRecordSummary
	var lastFailedRec models.BackupRecord
	if err := s.db.Where("status = ?", "failed").Order("start_time DESC").First(&lastFailedRec).Error; err == nil {
		lastFailedPtr = &BackupOverviewRecordSummary{
			ID:           lastFailedRec.ID,
			BackupType:   lastFailedRec.BackupType,
			StartTime:    lastFailedRec.StartTime,
			EndTime:      lastFailedRec.EndTime,
			ErrorMessage: lastFailedRec.ErrorMessage,
		}
	}

	var pendingOrRunning int64
	if err := s.db.Model(&models.BackupRecord{}).
		Where("status IN ?", []string{"pending", "running"}).
		Count(&pendingOrRunning).Error; err != nil {
		return nil, err
	}

	since24h := time.Now().Add(-24 * time.Hour)
	var recentSuccess, recentFailed int64
	if err := s.db.Model(&models.BackupRecord{}).
		Where("status = ? AND start_time >= ?", "success", since24h).
		Count(&recentSuccess).Error; err != nil {
		return nil, err
	}
	if err := s.db.Model(&models.BackupRecord{}).
		Where("status = ? AND start_time >= ?", "failed", since24h).
		Count(&recentFailed).Error; err != nil {
		return nil, err
	}

	return &BackupOverviewResponse{
		Runner:      runner,
		DBSizeBytes: dbSize,
		Configs: BackupOverviewConfigs{
			Total:   totalConfigs,
			Enabled: enabledConfigs,
		},
		LastSuccess:      lastSuccessPtr,
		LastFailed:       lastFailedPtr,
		PendingOrRunning: pendingOrRunning,
		Recent24h: BackupOverviewRecent24h{
			Success: recentSuccess,
			Failed:  recentFailed,
		},
	}, nil
}

func (s *BackupService) loadConfigNameMap() map[string]string {
	var configs []models.BackupConfig
	_ = s.db.Select("id, name").Find(&configs).Error
	res := make(map[string]string, len(configs))
	for _, c := range configs {
		res[c.ID] = c.Name
	}
	return res
}

func toBackupRecordItem(rec models.BackupRecord, configName string) BackupRecordItem {
	return BackupRecordItem{
		ID:             rec.ID,
		BackupConfigID: rec.BackupConfigID,
		ConfigName:     configName,
		BackupType:     rec.BackupType,
		TriggerType:    rec.TriggerType,
		TriggeredBy:    rec.TriggeredBy,
		Status:         rec.Status,
		StartTime:      rec.StartTime,
		EndTime:        rec.EndTime,
		DurationMs:     rec.DurationMs,
		BackupSize:     rec.BackupSize,
		FilePath:       rec.FilePath,
		ErrorMessage:   rec.ErrorMessage,
		CreatedBy:      rec.CreatedBy,
	}
}

func isValidBackupType(t string) bool {
	return t == "full" || t == "base" || t == "incremental"
}

func toIntValue(v interface{}) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		if float64(int(n)) == n {
			return int(n), true
		}
		return 0, false
	default:
		return 0, false
	}
}
