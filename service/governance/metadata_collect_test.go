package governance

import (
	"datahub-service/service/models"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func setupMetadataTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("failed to open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&models.Metadata{},
		&models.MetadataCollectLog{},
		&models.DataLineage{},
		&models.DataInterface{},
		&models.ThematicInterface{},
		&models.ApiApplication{},
		&models.ApiInterface{},
		&models.DataSource{},
	); err != nil {
		t.Fatalf("failed to migrate models: %v", err)
	}
	return db
}

func TestMergeTechnicalContentPreservesCustom(t *testing.T) {
	oldContent := models.JSONB{
		"schema": "old_schema",
		"custom": map[string]any{
			"description": "业务描述",
			"owner":       "张三",
		},
	}
	fresh := map[string]any{
		"schema":  "new_schema",
		"columns": []any{map[string]any{"name": "id"}},
	}

	merged := mergeTechnicalContent(oldContent, fresh)
	if merged["schema"] != "new_schema" {
		t.Fatalf("expected schema updated, got %v", merged["schema"])
	}
	custom, ok := merged["custom"].(map[string]any)
	if !ok || custom["description"] != "业务描述" || custom["owner"] != "张三" {
		t.Fatalf("expected custom preserved, got %#v", merged["custom"])
	}
}

func TestColumnsFromTableFieldsConfig(t *testing.T) {
	cfg := models.JSONB{
		"field_1": map[string]any{
			"name_en":        "name",
			"name_zh":        "姓名",
			"data_type":      "varchar",
			"order_num":      float64(2),
			"is_nullable":    true,
			"is_primary_key": false,
			"description":    "员工姓名",
		},
		"field_0": map[string]any{
			"name_en":        "id",
			"name_zh":        "工号",
			"data_type":      "varchar",
			"order_num":      float64(1),
			"is_nullable":    false,
			"is_primary_key": true,
			"description":    "主键",
		},
	}

	cols := columnsFromTableFieldsConfig(cfg)
	if len(cols) != 2 {
		t.Fatalf("expected 2 columns, got %d", len(cols))
	}
	if cols[0]["name"] != "id" || cols[0]["is_primary_key"] != true {
		t.Fatalf("expected first col to be id PK, got %#v", cols[0])
	}
	if cols[1]["name"] != "name" || cols[1]["nullable"] != true {
		t.Fatalf("expected second col to be name, got %#v", cols[1])
	}
}

func TestUpdateMetadataWithCustomAndLineage(t *testing.T) {
	db := setupMetadataTestDB(t)
	svc := NewGovernanceService(db)

	relType := "interface"
	relID := "if-1"
	m := &models.Metadata{
		ID:                "meta-1",
		Type:              "technical",
		Name:              "集团员工信息",
		Content:           models.JSONB{"schema": "basic_group_employee", "table": "group_employee"},
		RelatedObjectType: &relType,
		RelatedObjectID:   &relID,
		CreatedAt:         time.Now(),
		UpdatedAt:         time.Now(),
	}
	if err := db.Create(m).Error; err != nil {
		t.Fatalf("create metadata failed: %v", err)
	}

	updated, err := svc.UpdateMetadataWithCustom("meta-1", &UpdateMetadataRequest{
		Name: "集团员工信息（主数据）",
		Custom: map[string]any{
			"description": "员工主数据",
			"owner":       "admin",
		},
	}, "admin")
	if err != nil {
		t.Fatalf("UpdateMetadataWithCustom failed: %v", err)
	}
	if updated.Name != "集团员工信息（主数据）" {
		t.Fatalf("expected updated name, got %s", updated.Name)
	}
	if updated.Content["schema"] != "basic_group_employee" {
		t.Fatalf("technical field schema should be preserved")
	}
	customMap := updated.Content["custom"].(map[string]any)
	if customMap["description"] != "员工主数据" {
		t.Fatalf("expected custom description saved, got %#v", customMap)
	}

	// Verify lineage BFS with Omit("DeletedAt")
	edge := models.DataLineage{
		ID:               deterministicLineageID("interface", "if-1", "thematic_interface", "ti-1", "transformed"),
		SourceObjectID:   "if-1",
		SourceObjectType: "interface",
		TargetObjectID:   "ti-1",
		TargetObjectType: "thematic_interface",
		RelationType:     "transformed",
		Confidence:       1,
		IsActive:         true,
		CreatedBy:        "system",
	}
	if err := db.Omit("DeletedAt").Create(&edge).Error; err != nil {
		t.Fatalf("create lineage failed: %v", err)
	}

	graph, err := svc.GetDataLineage("if-1", "interface", "both", 3)
	if err != nil {
		t.Fatalf("GetDataLineage failed: %v", err)
	}
	if len(graph.Nodes) != 2 || len(graph.Edges) != 1 {
		t.Fatalf("expected 2 nodes and 1 edge, got %d nodes, %d edges", len(graph.Nodes), len(graph.Edges))
	}
}
