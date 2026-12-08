package store

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"
)

// Protocol 是用户的接入协议；与 Key 一起构成用户身份，同名 Key 在不同协议下是不同用户
// （同一个 uuid 可以同时存在于 vmess 与 vless 两行）。
type Protocol string

const (
	// ProtocolVMESS 是 VMess 用户：以 uuid 作凭据，进 v2ray 插件的 vmess 入站。
	ProtocolVMESS Protocol = "vmess"
	// ProtocolVLESS 是 VLESS 用户：以 uuid 作凭据，进 v2ray 插件的 vless 入站。
	ProtocolVLESS Protocol = "vless"
	// ProtocolVNV1 是自有协议用户：以 UserAuth 帧出示共享密钥接入。
	ProtocolVNV1 Protocol = "vn-v1"
	// ProtocolSS 是 shadowsocks 用户：以连接密码作凭据。
	ProtocolSS Protocol = "ss"
)

// Valid 报告 Protocol 是否为已知协议。
func (p Protocol) Valid() bool {
	switch p {
	case ProtocolVMESS, ProtocolVLESS, ProtocolVNV1, ProtocolSS:
		return true
	default:
		return false
	}
}

// UsesUUID 报告该协议的凭据是否为 UUID（vmess 与 vless 是，其余是共享密钥或密码）。
func (p Protocol) UsesUUID() bool { return p == ProtocolVMESS || p == ProtocolVLESS }

// UserStatus 是用户的启停状态：1 = 启用，0 = 停用；停用的用户在认证阶段即被拒绝。
// 零值即停用，因此新增用户时调用方必须显式给出（管理台表单默认选启用）。
type UserStatus int

const (
	// UserDisabled 表示用户已停用：四个入站都不再接受它的凭据。
	UserDisabled UserStatus = 0
	// UserEnabled 表示用户已启用。
	UserEnabled UserStatus = 1
)

// Valid 报告 UserStatus 是否为已知取值。
func (s UserStatus) Valid() bool { return s == UserDisabled || s == UserEnabled }

// UserBinding 是用户绑定表的 GORM 模型：身份是 (protocol, user_key)。
type UserBinding struct {
	ID        uint64     `gorm:"column:id;primaryKey;autoIncrement"`
	Key       string     `gorm:"column:user_key;size:128;not null;uniqueIndex:idx_user_identity"`
	Protocol  Protocol   `gorm:"column:protocol;size:32;not null;uniqueIndex:idx_user_identity"`
	Name      string     `gorm:"column:name;size:128;not null"`
	Client    string     `gorm:"column:client;size:255;not null"`
	Status    UserStatus `gorm:"column:status;not null"`
	Config    UserConfig `gorm:"column:config;type:text"`
	CreatedAt time.Time  `gorm:"column:created_at"`
	UpdatedAt time.Time  `gorm:"column:updated_at"`
}

// TableName 固定表名，避免 GORM 按类型名复数推断。
func (UserBinding) TableName() string { return "vn_user_bindings" }

// UserConfig 是用户记录 Config 列的 JSON 结构：上下行限速（字节/秒，0 = 不限）、
// 该用户会话的日志级别（空视为 info）与出站规则名。
type UserConfig struct {
	// SSMethod 为空时沿用 SS 插件的默认加密方法。
	SSMethod  string `json:"ss_method,omitempty"`
	UpLimit   int64  `json:"up_limit,omitempty"`
	DownLimit int64  `json:"down_limit,omitempty"`
	LogLevel  string `json:"log_level,omitempty"`
	// Rule 是该用户使用的出站规则名（服务端 rule.<name>）；空视为预置的 default。
	Rule string `json:"rule,omitempty"`
}

// Encode 序列化用户配置；全零返回空串，避免库里堆积空对象。
func (c UserConfig) Encode() string {
	if c == (UserConfig{}) {
		return ""
	}
	b, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	return string(b)
}

// Value 实现 driver.Valuer：把配置写进 text 列。
func (c UserConfig) Value() (driver.Value, error) { return c.Encode(), nil }

// Scan 实现 sql.Scanner：把 text 列读回配置；空串或非法 JSON 一律落成零值。
func (c *UserConfig) Scan(value any) error {
	*c = UserConfig{}
	b, err := configColumn(value)
	if err != nil || len(b) == 0 {
		return err
	}
	if err := json.Unmarshal(b, c); err != nil {
		*c = UserConfig{}
	}
	return nil
}

// validateUser 校验用户记录的必要字段。
func validateUser(b UserBinding) error {
	if b.Key == "" {
		return fmt.Errorf("store: user binding requires key")
	}
	if !b.Protocol.Valid() {
		return fmt.Errorf("store: user binding requires a known protocol, got %q", b.Protocol)
	}
	if b.Name == "" {
		return fmt.Errorf("store: user binding requires name")
	}
	if !b.Status.Valid() {
		return fmt.Errorf("store: user binding requires status 0 or 1, got %d", int(b.Status))
	}
	if b.Client == "" {
		return fmt.Errorf("store: user binding requires client")
	}
	return nil
}
