/*
 * @module service/models/basic_library
 * @description 数据基础库相关模型定义，包括基础库、接口、数据源等核心实体
 * @architecture DDD领域驱动设计 - 实体模型
 * @documentReference dev_docs/model.md
 * @stateFlow 数据基础库生命周期管理
 * @rules 遵循数据库设计规范，确保数据完整性和一致性
 * @dependencies gorm.io/gorm, github.com/google/uuid
 * @refs dev_docs/requirements.md
 */

package models

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// MaskedSecretPlaceholder 脱敏配置占位符
const MaskedSecretPlaceholder = "******"

var nonSecretConfigKeys = map[string]bool{
	"api_key_header":    true,
	"token_endpoint":    true,
	"token_url":         true,
	"token_type":        true,
	"token_path":        true,
	"token_field":       true,
	"grant_type":        true,
	"auth_type":         true,
	"auth_header":       true,
	"session_id_header": true,
	"header_name":       true,
	"username":          true,
	"user":              true,
	"user_field":        true,
	"password_field":    true,
}

// IsSecretConfigKey 判断配置键是否属于敏感凭据字段
func IsSecretConfigKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" || nonSecretConfigKeys[lower] {
		return false
	}
	secretTokens := []string{
		"password",
		"passwd",
		"secret",
		"token",
		"api_key",
		"apikey",
		"access_key",
		"private_key",
		"passphrase",
		"authorization",
		"auth_value",
		"credential",
	}
	for _, tok := range secretTokens {
		if strings.Contains(lower, tok) {
			return true
		}
	}
	return false
}

func cloneMapAndSanitize(src map[string]interface{}) map[string]interface{} {
	if src == nil {
		return nil
	}
	dst := make(map[string]interface{}, len(src))
	for k, v := range src {
		switch typed := v.(type) {
		case map[string]interface{}:
			dst[k] = cloneMapAndSanitize(typed)
		case JSONB:
			dst[k] = cloneMapAndSanitize(map[string]interface{}(typed))
		case string:
			if IsSecretConfigKey(k) && typed != "" {
				dst[k] = MaskedSecretPlaceholder
			} else {
				dst[k] = typed
			}
		default:
			if IsSecretConfigKey(k) && v != nil {
				dst[k] = MaskedSecretPlaceholder
			} else {
				dst[k] = v
			}
		}
	}
	return dst
}

// SanitizeConnectionConfig 深拷贝并脱敏连接配置中的敏感字段
func SanitizeConnectionConfig(cfg JSONB) JSONB {
	if cfg == nil {
		return nil
	}
	return JSONB(cloneMapAndSanitize(map[string]interface{}(cfg)))
}

// RestoreMaskedSecrets 将更新请求中的掩码/空敏感字段恢复为已有配置中的真实值
func RestoreMaskedSecrets(incoming, existing map[string]interface{}) map[string]interface{} {
	if incoming == nil {
		return nil
	}
	merged := make(map[string]interface{}, len(incoming))
	for k, v := range incoming {
		switch typed := v.(type) {
		case map[string]interface{}:
			var existingSub map[string]interface{}
			if existing != nil {
				if rawSub, ok := existing[k].(map[string]interface{}); ok {
					existingSub = rawSub
				} else if rawSubJSONB, ok := existing[k].(JSONB); ok {
					existingSub = map[string]interface{}(rawSubJSONB)
				}
			}
			merged[k] = RestoreMaskedSecrets(typed, existingSub)
		case JSONB:
			var existingSub map[string]interface{}
			if existing != nil {
				if rawSub, ok := existing[k].(map[string]interface{}); ok {
					existingSub = rawSub
				} else if rawSubJSONB, ok := existing[k].(JSONB); ok {
					existingSub = map[string]interface{}(rawSubJSONB)
				}
			}
			merged[k] = RestoreMaskedSecrets(map[string]interface{}(typed), existingSub)
		default:
			if IsSecretConfigKey(k) && existing != nil {
				isUnchanged := v == nil
				if s, ok := v.(string); ok {
					trimmed := strings.TrimSpace(s)
					if trimmed == "" || trimmed == MaskedSecretPlaceholder {
						isUnchanged = true
					}
				}
				if isUnchanged {
					if oldVal, ok := existing[k]; ok {
						merged[k] = oldVal
						continue
					}
				}
			}
			merged[k] = v
		}
	}
	if existing != nil {
		for k, oldVal := range existing {
			if _, exists := merged[k]; !exists && IsSecretConfigKey(k) {
				merged[k] = oldVal
			}
		}
	}
	return merged
}

// BasicLibrary 数据基础库模型
type BasicLibrary struct {
	ID          string        `json:"id" gorm:"primaryKey;type:varchar(36)" example:"550e8400-e29b-41d4-a716-446655440000"`
	NameZh      string        `json:"name_zh" gorm:"not null;size:255" example:"用户数据基础库"`
	NameEn      string        `json:"name_en" gorm:"not null;unique;size:255" example:"user_basic_library"`
	Description string        `json:"description" gorm:"size:1000" example:"存储用户基础信息的数据库"`
	CreatedAt   time.Time     `json:"created_at" gorm:"not null;default:CURRENT_TIMESTAMP"`
	CreatedBy   string        `json:"created_by" gorm:"not null;default:'system';size:100"`
	UpdatedAt   time.Time     `json:"updated_at" gorm:"not null;default:CURRENT_TIMESTAMP"`
	UpdatedBy   string        `json:"updated_by" gorm:"not null;default:'system';size:100"`
	Status      string        `json:"status" gorm:"not null;default:'active';size:20" example:"active"`
	DataSources []*DataSource `json:"data_sources,omitempty" gorm:"foreignKey:LibraryID"`
	// 关联关系
	Interfaces []DataInterface `json:"interfaces,omitempty" gorm:"foreignKey:LibraryID"`
}

// DataInterface 数据接口模型
type DataInterface struct {
	ID                string    `json:"id" gorm:"primaryKey;type:varchar(36)"`
	LibraryID         string    `json:"library_id" gorm:"not null;type:varchar(36);index"`
	NameZh            string    `json:"name_zh" gorm:"not null;size:255"`
	NameEn            string    `json:"name_en" gorm:"not null;size:255"`
	Type              string    `json:"type" gorm:"not null;size:20"` // realtime, batch
	Description       string    `json:"description" gorm:"size:1000"`
	CreatedAt         time.Time `json:"created_at" gorm:"not null;default:CURRENT_TIMESTAMP"`
	CreatedBy         string    `json:"created_by" gorm:"not null;default:'system';size:100"`
	UpdatedAt         time.Time `json:"updated_at" gorm:"not null;default:CURRENT_TIMESTAMP"`
	UpdatedBy         string    `json:"updated_by" gorm:"not null;default:'system';size:100"`
	Status            string    `json:"status" gorm:"not null;default:'active';size:20"`
	IsTableCreated    bool      `json:"is_table_created" gorm:"not null;default:false"`
	DataSourceID      string    `json:"data_source_id" gorm:"type:varchar(36)"`
	InterfaceConfig   JSONB     `json:"interface_config" gorm:"type:jsonb"`
	ParseConfig       JSONB     `json:"parse_config" gorm:"type:jsonb"`
	TableFieldsConfig JSONB     `json:"table_fields_config" gorm:"type:jsonb"`
	// 关联关系
	BasicLibrary BasicLibrary    `json:"basic_library,omitempty" gorm:"foreignKey:LibraryID"`
	DataSource   DataSource      `json:"data_source,omitempty" gorm:"foreignKey:DataSourceID"`
	CleanRules   []CleansingRule `json:"clean_rules,omitempty" gorm:"foreignKey:InterfaceID"`
}

// DataSource 数据源模型
type DataSource struct {
	ID               string    `json:"id" gorm:"primaryKey;type:varchar(36)"`
	LibraryID        string    `json:"library_id" gorm:"not null;type:varchar(36);index"`
	Name             string    `json:"name" gorm:"not null;size:255;default:''"`
	Category         string    `json:"category" gorm:"not null;size:50"` // stream, http, db, file
	Type             string    `json:"type" gorm:"not null;size:50;default:''"`
	Status           string    `json:"status" gorm:"not null;default:'active';size:20"` // active, inactive
	ConnectionConfig JSONB     `json:"connection_config" gorm:"type:jsonb;not null"`
	ParamsConfig     JSONB     `json:"params_config" gorm:"type:jsonb"`
	Script           string    `json:"script" gorm:"type:text"`                      // 动态执行脚本，用于特殊认证处理
	ScriptEnabled    bool      `json:"script_enabled" gorm:"not null;default:false"` // 是否启用脚本执行
	CreatedAt        time.Time `json:"created_at" gorm:"not null;default:CURRENT_TIMESTAMP"`
	CreatedBy        string    `json:"created_by" gorm:"not null;default:'system';size:100"`
	UpdatedAt        time.Time `json:"updated_at" gorm:"not null;default:CURRENT_TIMESTAMP"`
	UpdatedBy        string    `json:"updated_by" gorm:"not null;default:'system';size:100"`
	// 关联关系
	BasicLibrary BasicLibrary `json:"basic_library,omitempty" gorm:"foreignKey:LibraryID"`
	// 非持久化运行状态信息（用于列表直接展示）
	OnlineStatus  string     `json:"online_status,omitempty" gorm:"-"`
	LastTestTime  *time.Time `json:"last_test_time,omitempty" gorm:"-"`
	LastErrorTime *time.Time `json:"last_error_time,omitempty" gorm:"-"`
	HealthScore   int        `json:"health_score" gorm:"-"`
	ErrorMessage  string     `json:"error_message,omitempty" gorm:"-"`
}

// MarshalJSON 序列化数据源时自动脱敏 connection_config 中的敏感凭据
func (ds DataSource) MarshalJSON() ([]byte, error) {
	type Alias DataSource
	sanitized := Alias(ds)
	if ds.ConnectionConfig != nil {
		sanitized.ConnectionConfig = SanitizeConnectionConfig(ds.ConnectionConfig)
	}
	return json.Marshal(sanitized)
}

// CleansingRule 数据清洗规则模型
type CleansingRule struct {
	ID          string                 `json:"id" gorm:"primaryKey;type:varchar(36)"`
	InterfaceID string                 `json:"interface_id" gorm:"not null;type:varchar(36);index"`
	Type        string                 `json:"type" gorm:"not null;size:50"`
	Config      map[string]interface{} `json:"config" gorm:"type:jsonb;not null"`
	OrderNum    int                    `json:"order_num" gorm:"not null"`
	IsEnabled   bool                   `json:"is_enabled" gorm:"not null;default:true"`
	CreatedAt   time.Time              `json:"created_at" gorm:"not null;default:CURRENT_TIMESTAMP"`
	CreatedBy   string                 `json:"created_by" gorm:"not null;default:'system';size:100"`
}

// BeforeCreate GORM钩子，创建前生成UUID
func (bl *BasicLibrary) BeforeCreate(tx *gorm.DB) error {
	if bl.ID == "" {
		bl.ID = uuid.New().String()
	}
	if bl.CreatedBy == "" {
		bl.CreatedBy = "system"
	}
	if bl.UpdatedBy == "" {
		bl.UpdatedBy = "system"
	}
	return nil
}

// BeforeUpdate GORM钩子，更新前设置更新者
func (bl *BasicLibrary) BeforeUpdate(tx *gorm.DB) error {
	if bl.UpdatedBy == "" {
		bl.UpdatedBy = "system"
	}
	return nil
}

func (di *DataInterface) BeforeCreate(tx *gorm.DB) error {
	if di.ID == "" {
		di.ID = uuid.New().String()
	}
	if di.CreatedBy == "" {
		di.CreatedBy = "system"
	}
	if di.UpdatedBy == "" {
		di.UpdatedBy = "system"
	}
	return nil
}

func (di *DataInterface) BeforeUpdate(tx *gorm.DB) error {
	if di.UpdatedBy == "" {
		di.UpdatedBy = "system"
	}
	return nil
}

func (ds *DataSource) BeforeCreate(tx *gorm.DB) error {
	if ds.ID == "" {
		ds.ID = uuid.New().String()
	}
	if ds.CreatedBy == "" {
		ds.CreatedBy = "system"
	}
	if ds.UpdatedBy == "" {
		ds.UpdatedBy = "system"
	}
	return nil
}

func (ds *DataSource) BeforeUpdate(tx *gorm.DB) error {
	if ds.UpdatedBy == "" {
		ds.UpdatedBy = "system"
	}
	return nil
}

func (cr *CleansingRule) BeforeCreate(tx *gorm.DB) error {
	if cr.ID == "" {
		cr.ID = uuid.New().String()
	}
	if cr.CreatedBy == "" {
		cr.CreatedBy = "system"
	}
	return nil
}

// DataSourceStatus 数据源状态模型
type DataSourceStatus struct {
	ID              string                 `json:"id" gorm:"primaryKey;type:varchar(36)"`
	DataSourceID    string                 `json:"data_source_id" gorm:"not null;type:varchar(36);unique;index"`
	Status          string                 `json:"status" gorm:"not null;size:20;default:'unknown'"` // online, offline, error, testing
	LastTestTime    *time.Time             `json:"last_test_time,omitempty"`
	LastSyncTime    *time.Time             `json:"last_sync_time,omitempty"`
	LastErrorTime   *time.Time             `json:"last_error_time,omitempty"`
	ErrorMessage    string                 `json:"error_message,omitempty" gorm:"type:text"`
	ConnectionInfo  map[string]interface{} `json:"connection_info,omitempty" gorm:"type:jsonb"`  // 连接统计信息
	PerformanceInfo map[string]interface{} `json:"performance_info,omitempty" gorm:"type:jsonb"` // 性能统计信息
	SyncStatistics  map[string]interface{} `json:"sync_statistics,omitempty" gorm:"type:jsonb"`  // 同步统计信息
	HealthScore     int                    `json:"health_score" gorm:"default:0"`                // 健康评分 0-100
	UpdatedAt       time.Time              `json:"updated_at" gorm:"not null;default:CURRENT_TIMESTAMP"`

	// 关联关系
	DataSource DataSource `json:"data_source,omitempty" gorm:"foreignKey:DataSourceID"`
}

// InterfaceStatus 接口状态模型
type InterfaceStatus struct {
	ID              string                 `json:"id" gorm:"primaryKey;type:varchar(36)"`
	InterfaceID     string                 `json:"interface_id" gorm:"not null;type:varchar(36);unique;index"`
	Status          string                 `json:"status" gorm:"not null;size:20;default:'unknown'"` // active, inactive, error, testing
	LastTestTime    *time.Time             `json:"last_test_time,omitempty"`
	LastQueryTime   *time.Time             `json:"last_query_time,omitempty"`
	LastErrorTime   *time.Time             `json:"last_error_time,omitempty"`
	ErrorMessage    string                 `json:"error_message,omitempty" gorm:"type:text"`
	QueryStatistics map[string]interface{} `json:"query_statistics,omitempty" gorm:"type:jsonb"` // 查询统计
	DataStatistics  map[string]interface{} `json:"data_statistics,omitempty" gorm:"type:jsonb"`  // 数据统计
	PerformanceInfo map[string]interface{} `json:"performance_info,omitempty" gorm:"type:jsonb"` // 性能信息
	QualityScore    int                    `json:"quality_score" gorm:"default:0"`               // 数据质量评分 0-100
	UpdatedAt       time.Time              `json:"updated_at" gorm:"not null;default:CURRENT_TIMESTAMP"`

	// 关联关系
	DataInterface DataInterface `json:"data_interface,omitempty" gorm:"foreignKey:InterfaceID"`
}

func (dss *DataSourceStatus) BeforeCreate(tx *gorm.DB) error {
	if dss.ID == "" {
		dss.ID = uuid.New().String()
	}
	return nil
}

func (is *InterfaceStatus) BeforeCreate(tx *gorm.DB) error {
	if is.ID == "" {
		is.ID = uuid.New().String()
	}
	return nil
}
