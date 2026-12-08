package store

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"
)

// PortMapping 是端口映射规则的 GORM 模型：remote_port 全表唯一，流量列随转发累加。
type PortMapping struct {
	ID         uint64     `gorm:"column:id;primaryKey;autoIncrement"`
	Client     string     `gorm:"column:client;size:255;not null;index"`
	RemotePort int        `gorm:"column:remote_port;not null;uniqueIndex"`
	LocalHost  string     `gorm:"column:local_host;size:255;not null"`
	LocalPort  int        `gorm:"column:local_port;not null"`
	Config     PortConfig `gorm:"column:config;type:text"`
	Enabled    bool       `gorm:"column:enabled;not null"`
	Remark     string     `gorm:"column:remark;size:255"`
	Up         int64      `gorm:"column:up_bytes;not null;default:0"`
	Down       int64      `gorm:"column:down_bytes;not null;default:0"`
	CreatedAt  time.Time  `gorm:"column:created_at"`
	UpdatedAt  time.Time  `gorm:"column:updated_at"`
}

// TableName 固定表名，避免 GORM 按类型名复数推断。
func (PortMapping) TableName() string { return "vn_port_mappings" }

// PortConfig 是端口映射记录 Config 列的 JSON 结构；限速键与 UserConfig 一致，
// 便于运维按同一套口径理解与脚本读写。
type PortConfig struct {
	UpLimit   int64  `json:"up_limit,omitempty"`
	DownLimit int64  `json:"down_limit,omitempty"`
	CertPEM   string `json:"cert_pem,omitempty"`
	KeyPEM    string `json:"key_pem,omitempty"`
}

// ParsePortConfig 解析端口映射配置 JSON；空串或非法 JSON 返回零值（视为不限速）。
func ParsePortConfig(raw string) PortConfig {
	var c PortConfig
	if raw == "" {
		return c
	}
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return PortConfig{}
	}
	return c
}

// Encode 序列化端口映射配置；全零返回空串，避免库里堆积空对象。
func (c PortConfig) Encode() string {
	if c.UpLimit == 0 && c.DownLimit == 0 && c.CertPEM == "" && c.KeyPEM == "" {
		return ""
	}
	b, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	return string(b)
}

// Value 实现 driver.Valuer：把配置写进 text 列。
func (c PortConfig) Value() (driver.Value, error) { return c.Encode(), nil }

// Scan 实现 sql.Scanner：把 text 列读回配置；空串或非法 JSON 一律落成零值。
func (c *PortConfig) Scan(value any) error {
	*c = PortConfig{}
	b, err := configColumn(value)
	if err != nil || len(b) == 0 {
		return err
	}
	if err := json.Unmarshal(b, c); err != nil {
		*c = PortConfig{}
	}
	return nil
}

// validatePortMapping 校验映射规则的必要字段与取值范围。
func validatePortMapping(m PortMapping) error {
	if m.Client == "" {
		return fmt.Errorf("store: port mapping requires client")
	}
	if len(m.Client) > 255 {
		return fmt.Errorf("store: port mapping client name too long (max 255)")
	}
	if m.RemotePort < 1 || m.RemotePort > 65535 {
		return fmt.Errorf("store: port mapping remote port must be in 1..65535, got %d", m.RemotePort)
	}
	if m.LocalHost == "" {
		return fmt.Errorf("store: port mapping requires local host")
	}
	if len(m.LocalHost) > 255 {
		return fmt.Errorf("store: port mapping local host too long (max 255)")
	}
	if m.LocalPort < 1 || m.LocalPort > 65535 {
		return fmt.Errorf("store: port mapping local port must be in 1..65535, got %d", m.LocalPort)
	}
	if m.Config.UpLimit < 0 || m.Config.DownLimit < 0 {
		return fmt.Errorf("store: port mapping limits must be non-negative")
	}
	if (m.Config.CertPEM == "") != (m.Config.KeyPEM == "") {
		return fmt.Errorf("store: port mapping TLS certificate and key must be provided together")
	}
	return nil
}
