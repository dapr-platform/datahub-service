package models

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// MetadataCollectLog 元数据采集日志模型
type MetadataCollectLog struct {
	ID             string     `gorm:"primaryKey;type:uuid" json:"id"`
	TriggerType    string     `gorm:"column:trigger_type;type:varchar(20);not null" json:"trigger_type"` // manual / auto
	Status         string     `gorm:"column:status;type:varchar(20);not null" json:"status"`             // success / failed / running
	Total          int        `gorm:"column:total;not null;default:0" json:"total"`
	CreatedCount   int        `gorm:"column:created_count;not null;default:0" json:"created_count"`
	UpdatedCount   int        `gorm:"column:updated_count;not null;default:0" json:"updated_count"`
	FailedCount    int        `gorm:"column:failed_count;not null;default:0" json:"failed_count"`
	LineageCreated int        `gorm:"column:lineage_created;not null;default:0" json:"lineage_created"`
	LineageDeleted int        `gorm:"column:lineage_deleted;not null;default:0" json:"lineage_deleted"`
	ErrorMessage   *string    `gorm:"column:error_message;type:text" json:"error_message"`
	StartedAt      time.Time  `gorm:"column:started_at;not null" json:"started_at"`
	FinishedAt     *time.Time `gorm:"column:finished_at" json:"finished_at"`
	CreatedBy      string     `gorm:"column:created_by;type:varchar(64);not null;default:'system'" json:"created_by"`
}

// TableName 指定表名
func (MetadataCollectLog) TableName() string {
	return "metadata_collect_logs"
}

// BeforeCreate 创建前自动生成UUID
func (m *MetadataCollectLog) BeforeCreate(tx *gorm.DB) error {
	if m.ID == "" {
		m.ID = uuid.New().String()
	}
	if m.CreatedBy == "" {
		m.CreatedBy = "system"
	}
	return nil
}
