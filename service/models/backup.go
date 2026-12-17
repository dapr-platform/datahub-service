package models

import (
	"time"
)

// BackupRunnerHeartbeat 备份执行器心跳模型
type BackupRunnerHeartbeat struct {
	ID              string    `gorm:"primaryKey;type:varchar(64)" json:"id"`
	Hostname        string    `gorm:"column:hostname;type:varchar(128)" json:"hostname"`
	PID             int       `gorm:"column:pid" json:"pid"`
	Version         string    `gorm:"column:version;type:varchar(32)" json:"version"`
	LastHeartbeatAt time.Time `gorm:"column:last_heartbeat_at;not null" json:"last_heartbeat_at"`
	LastError       *string   `gorm:"column:last_error;type:text" json:"last_error"`
}

// TableName 指定表名
func (BackupRunnerHeartbeat) TableName() string {
	return "backup_runner_heartbeats"
}
