package store

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"

	"github.com/hhy50/vnray/internal/protocol"
)

// ClientType 是客户端种类；当前只有一种自有代理客户端，字段留作扩展。
type ClientType string

// ClientTypeProxy 是自有协议的代理客户端。
const ClientTypeProxy ClientType = "proxy"

// ClientTypeLocal 是服务端本机出口（server_proxy）登记的本机客户端。
const ClientTypeLocal ClientType = "local"

// ClientBinding 是客户端注册表的 GORM 模型：client_key 唯一，Config 存客户端上报的
// 快照，ServerConfig 存服务端下发的运维配置。
type ClientBinding struct {
	ID           uint64       `gorm:"column:id;primaryKey;autoIncrement"`
	Key          string       `gorm:"column:client_key;size:255;not null;uniqueIndex"`
	Type         ClientType   `gorm:"column:client_type;size:32;not null"`
	Config       string       `gorm:"column:config;type:text"`
	ServerConfig ClientConfig `gorm:"column:server_config;type:text"`
	CreatedAt    time.Time    `gorm:"column:created_at"`
	UpdatedAt    time.Time    `gorm:"column:updated_at"`
}

// TableName 固定表名，避免 GORM 按类型名复数推断。
func (ClientBinding) TableName() string { return "vn_client_bindings" }

// ClientConfig 是 server_config 列的 JSON 文档：内嵌的两项原样下发给客户端，另两项
// 只在服务端生效。未识别的键与解析失败的原文都原样保留，读写往返不丢运维手写的内容。
type ClientConfig struct {
	protocol.ClientConfig
	// LogLevel 是该客户端会话的日志级别，空串视为 info。
	LogLevel string `json:"log_level,omitempty"`
	// Concurrency 是同时路由到这个客户端的隧道流上限；0 = 不限。仅服务端生效，
	// 不出现在 PushConfig 里。
	Concurrency int `json:"concurrency,omitempty"`
	// extra 是未识别的键，只参与往返，代码不读。
	extra map[string]json.RawMessage
	// broken 是解析失败时的原文；非空意味着这一行不是合法 JSON 对象，写回时原样保留。
	broken string
}

// clientConfigKeys 是 ClientConfig 认识的键，解析时从 extra 里剔除。
var clientConfigKeys = [...]string{"custom_hosts", "ip_maps", "log_level", "concurrency"}

// flatClientConfig 是编解码用的扁平镜像：内嵌的两项与外层两项落在同一层。
type flatClientConfig struct {
	protocol.ClientConfig
	LogLevel    string `json:"log_level,omitempty"`
	Concurrency int    `json:"concurrency,omitempty"`
}

// MarshalJSON 把已知字段与未识别的键平铺成一个对象；键按字典序输出，便于 diff。
func (c ClientConfig) MarshalJSON() ([]byte, error) {
	known, err := json.Marshal(flatClientConfig{
		ClientConfig: c.ClientConfig,
		LogLevel:     c.LogLevel,
		Concurrency:  c.Concurrency,
	})
	if err != nil {
		return nil, err
	}
	if len(c.extra) == 0 {
		return known, nil
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(known, &out); err != nil {
		return nil, err
	}
	for k, v := range c.extra {
		if _, taken := out[k]; !taken {
			out[k] = v
		}
	}
	return json.Marshal(out)
}

// UnmarshalJSON 解出已知字段，其余键收进 extra。
func (c *ClientConfig) UnmarshalJSON(b []byte) error {
	var known flatClientConfig
	if err := json.Unmarshal(b, &known); err != nil {
		return err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		return err
	}
	for _, k := range clientConfigKeys {
		delete(all, k)
	}
	if len(all) == 0 {
		all = nil
	}
	*c = ClientConfig{ClientConfig: known.ClientConfig, LogLevel: known.LogLevel, Concurrency: known.Concurrency, extra: all}
	return nil
}

// Encode 序列化运维配置；全零返回空串，解析失败的原文原样写回。
func (c ClientConfig) Encode() string {
	if c.broken != "" {
		return c.broken
	}
	if c.empty() {
		return ""
	}
	b, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	return string(b)
}

// Value 实现 driver.Valuer：把配置写进 text 列。
func (c ClientConfig) Value() (driver.Value, error) { return c.Encode(), nil }

// Scan 实现 sql.Scanner：空串落零值；无法解析的原文存进 broken，写回时原样保留。
func (c *ClientConfig) Scan(value any) error {
	*c = ClientConfig{}
	b, err := configColumn(value)
	if err != nil || len(b) == 0 {
		return err
	}
	if err := json.Unmarshal(b, c); err != nil {
		*c = ClientConfig{broken: string(b)}
	}
	return nil
}

// Raw 返回解析失败的原文，供管理台原样展示；合法行返回空串。
func (c ClientConfig) Raw() string { return c.broken }

// empty 报告配置里既没有已知值也没有未识别的键。
func (c ClientConfig) empty() bool {
	return c.LogLevel == "" && c.Concurrency == 0 && len(c.extra) == 0 &&
		len(c.CustomHosts) == 0 && len(c.IPMaps) == 0
}

// ParseClientConfig 解析客户端配置 JSON；空串或非法 JSON 返回零值（日志级别取默认）。
func ParseClientConfig(raw string) ClientConfig {
	var c ClientConfig
	if raw == "" {
		return c
	}
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return ClientConfig{}
	}
	return c
}

// validateClient 校验客户端记录的必要字段。
func validateClient(b ClientBinding) error {
	if b.Key == "" {
		return fmt.Errorf("store: client binding requires key")
	}
	if b.Type == "" {
		return fmt.Errorf("store: client binding requires type")
	}
	return nil
}
