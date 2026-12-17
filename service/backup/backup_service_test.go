package backup

import (
	"datahub-service/service/models"
	"errors"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func setupBackupTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("failed to open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&models.BackupConfig{}, &models.BackupRecord{}, &models.BackupRunnerHeartbeat{}); err != nil {
		t.Fatalf("failed to migrate backup models: %v", err)
	}
	return db
}

func TestValidateStrategy(t *testing.T) {
	validCases := []struct {
		name     string
		bType    string
		strategy map[string]interface{}
	}{
		{
			name:  "daily valid",
			bType: "full",
			strategy: map[string]interface{}{
				"schedule":       map[string]interface{}{"kind": "daily", "time": "02:00"},
				"retention_days": 14,
				"compress":       true,
			},
		},
		{
			name:  "weekly valid",
			bType: "base",
			strategy: map[string]interface{}{
				"schedule":        map[string]interface{}{"kind": "weekly", "weekday": 7, "time": "01:00"},
				"retention_days":  28,
				"timeout_seconds": 7200,
			},
		},
		{
			name:  "hourly valid",
			bType: "incremental",
			strategy: map[string]interface{}{
				"schedule":       map[string]interface{}{"kind": "hourly", "minute": 15},
				"retention_days": 7,
			},
		},
	}

	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateStrategy(tc.bType, tc.strategy); err != nil {
				t.Fatalf("expected valid strategy, got %v", err)
			}
		})
	}

	invalidCases := []struct {
		name     string
		strategy map[string]interface{}
	}{
		{"nil strategy", nil},
		{"bad kind", map[string]interface{}{"schedule": map[string]interface{}{"kind": "monthly"}, "retention_days": 7}},
		{"bad time", map[string]interface{}{"schedule": map[string]interface{}{"kind": "daily", "time": "25:00"}, "retention_days": 7}},
		{"bad weekday", map[string]interface{}{"schedule": map[string]interface{}{"kind": "weekly", "weekday": 8, "time": "01:00"}, "retention_days": 7}},
		{"bad minute", map[string]interface{}{"schedule": map[string]interface{}{"kind": "hourly", "minute": 60}, "retention_days": 7}},
		{"bad retention", map[string]interface{}{"schedule": map[string]interface{}{"kind": "daily", "time": "01:00"}, "retention_days": 0}},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateStrategy("full", tc.strategy); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestBackupServiceCRUDAndTrigger(t *testing.T) {
	db := setupBackupTestDB(t)
	svc := NewBackupService(db)

	if err := svc.SeedDefaultConfigs(); err != nil {
		t.Fatalf("SeedDefaultConfigs failed: %v", err)
	}
	configs, err := svc.ListConfigs()
	if err != nil {
		t.Fatalf("ListConfigs failed: %v", err)
	}
	if len(configs) != 3 {
		t.Fatalf("expected 3 seed configs, got %d", len(configs))
	}

	// Only one enabled incremental config allowed
	enabled := true
	_, err = svc.CreateConfig(&BackupConfigRequest{
		Name:     "dup incremental",
		Type:     "incremental",
		Strategy: map[string]interface{}{"schedule": map[string]interface{}{"kind": "daily", "time": "10:00"}, "retention_days": 7},
		IsEnabled: &enabled,
	}, "tester")
	if !errors.Is(err, ErrBackupConflict) {
		t.Fatalf("expected ErrBackupConflict for second enabled incremental config, got %v", err)
	}

	// Create full config with is_enabled=false and verify false is persisted (not overridden by GORM default:true)
	disabled := false
	created, err := svc.CreateConfig(&BackupConfigRequest{
		Name:      "测试全量策略",
		Type:      "full",
		Strategy:  map[string]interface{}{"schedule": map[string]interface{}{"kind": "daily", "time": "03:00"}, "retention_days": 3},
		IsEnabled: &disabled,
	}, "admin")
	if err != nil {
		t.Fatalf("CreateConfig failed: %v", err)
	}
	if created.IsEnabled {
		t.Fatalf("expected IsEnabled=false to be persisted, got true")
	}
	var fetched models.BackupConfig
	if err := db.First(&fetched, "id = ?", created.ID).Error; err != nil {
		t.Fatalf("fetch created config failed: %v", err)
	}
	if fetched.IsEnabled {
		t.Fatalf("expected DB IsEnabled=false, got true")
	}
	if created.StorageLocation != "/data/db_backup/datahubdb/full" {
		t.Fatalf("unexpected default storage location: %s", created.StorageLocation)
	}

	// Trigger backup
	rec, err := svc.TriggerBackup(created.ID, "admin")
	if err != nil {
		t.Fatalf("TriggerBackup failed: %v", err)
	}
	if rec.Status != "pending" {
		t.Fatalf("expected pending status, got %s", rec.Status)
	}

	// Duplicate trigger must fail with conflict
	if _, err := svc.TriggerBackup(created.ID, "admin"); !errors.Is(err, ErrBackupConflict) {
		t.Fatalf("expected ErrBackupConflict on duplicate trigger, got %v", err)
	}

	// Delete while pending must fail with conflict
	if err := svc.DeleteConfig(created.ID); !errors.Is(err, ErrBackupConflict) {
		t.Fatalf("expected ErrBackupConflict on delete with pending record, got %v", err)
	}

	// Mark record success and delete config (history preserved)
	now := time.Now()
	db.Model(&models.BackupRecord{}).Where("id = ?", rec.ID).Updates(map[string]interface{}{"status": "success", "end_time": now})
	if err := svc.DeleteConfig(created.ID); err != nil {
		t.Fatalf("DeleteConfig failed after completion: %v", err)
	}

	listResp, err := svc.ListRecords(BackupRecordFilter{Page: 1, Size: 10, ConfigID: created.ID})
	if err != nil {
		t.Fatalf("ListRecords failed: %v", err)
	}
	if listResp.Total != 1 {
		t.Fatalf("expected historical record preserved, got total=%d", listResp.Total)
	}
}
