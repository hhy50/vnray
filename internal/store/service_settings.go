package store

import "time"

// ServiceSettingsInitializedKey 是旧版服务配置初始化标记；统一初始化时清理。
const ServiceSettingsInitializedKey = "initialized"

// ServiceSettingsModel 是 vn_service_settings 表的一行：一段运行时配置。
// 整份配置按段拆成多行（public_host / heartbeat / vless …），写一段只动一行。
type ServiceSettingsModel struct {
	Key       string    `gorm:"column:setting_key;primaryKey;size:64"`
	Value     string    `gorm:"column:setting_value;type:text"`
	UpdatedAt time.Time `gorm:"column:updated_at"`
}

// TableName 固定表名，避免 GORM 按类型名复数推断。
func (ServiceSettingsModel) TableName() string { return "vn_service_settings" }
