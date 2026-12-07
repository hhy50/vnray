package store

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/hhy50/vnray/internal/protocol"
)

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

// ClientConfig 是客户端记录 Config 列里服务端认识的字段；其余键由运维自由书写，
// 这里只取该客户端会话的日志级别、自定义 host 表、IP 段映射与并发上限。
type ClientConfig struct {
	LogLevel string `json:"log_level,omitempty"`
	// CustomHosts 是服务端下发的自定义域名映射，随认证应答下发给客户端。
	CustomHosts []protocol.CustomHost `json:"custom_hosts,omitempty"`
	// IPMaps 是服务端下发的 IPv4 段映射，随认证应答下发给客户端。
	IPMaps []protocol.IPMap `json:"ip_maps,omitempty"`
	// Concurrency 是同时路由到这个客户端的隧道流上限；0 = 不限。仅服务端生效，
	// 不出现在 PushConfig 里。
	Concurrency int `json:"concurrency,omitempty"`
}

// ClientRuntime 是握手与配置下发要用的客户端运行参数：日志级别、并发上限与
// 待下发的分层快照。三者同源同表，一次读出，免得握手路径为每项各查一次库。
type ClientRuntime struct {
	// LogLevel 是该客户端会话的日志级别，空串视为 info。
	LogLevel string
	// Concurrency 是该客户端的并发上限，0 表示不限。
	Concurrency int
	// Push 是随应答下发的分层配置快照。
	Push protocol.PushConfig
}

// UserTrafficDelta 是一条用户流量增量（字节）。
type UserTrafficDelta struct {
	Protocol Protocol
	Key      string
	Up       int64
	Down     int64
}

// TrafficBatch 是一轮流量落库的全部增量，按维度分组。
type TrafficBatch struct {
	Users        []UserTrafficDelta
	Clients      []ClientTrafficDelta
	PortMappings []PortMappingTrafficDelta
}

// ClientTrafficDelta 是一条客户端流量增量（字节）。
type ClientTrafficDelta struct {
	Key  string
	Up   int64
	Down int64
}

// PortMappingTrafficDelta 是一条端口映射流量增量（字节）。
type PortMappingTrafficDelta struct {
	ID   uint64
	Up   int64
	Down int64
}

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

// ClientType 是客户端种类；当前只有一种自有代理客户端，字段留作扩展。
type ClientType string

// ClientTypeProxy 是自有协议的代理客户端。
const ClientTypeProxy ClientType = "proxy"

// ClientTypeLocal 是服务端本机出口（server_proxy）登记的本机客户端。
const ClientTypeLocal ClientType = "local"

// AuthKey 是一条接入密钥，Scope 支持全部、分组或精确客户端名。
type AuthKey struct {
	ID        uint64
	Key       string
	Scope     string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// ValidateAuthScope 校验范围的三种合法形态："*"、"group:*" 或 "group:name"。
func ValidateAuthScope(scope string) error {
	if scope == "*" {
		return nil
	}
	group, name, found := strings.Cut(scope, ":")
	if !found || group == "" || name == "" || strings.Contains(group, "*") ||
		strings.Contains(name, ":") || (name != "*" && strings.Contains(name, "*")) {
		return fmt.Errorf(`store: auth scope must be "*", "group:*" or "group:name", got %q`, scope)
	}
	return nil
}

// ScopeMatches 报告范围是否覆盖一个合法的 group:name 客户端名。
func ScopeMatches(scope, name string) bool {
	group, client, found := strings.Cut(name, ":")
	if !found || group == "" || client == "" || strings.Contains(name, "*") || strings.Contains(client, ":") {
		return false
	}
	return scope == "*" || scope == group+":*" || scope == name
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

// UserTraffic 是一条用户的累计流量：Up/Down 是历次转发字节的总和，只增不减。
type UserTraffic struct {
	Protocol  Protocol
	Key       string
	Up        int64
	Down      int64
	UpdatedAt time.Time
}

// ClientTraffic 是一条客户端的累计流量，语义同 UserTraffic。
type ClientTraffic struct {
	Key       string
	Up        int64
	Down      int64
	UpdatedAt time.Time
}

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

// configColumn 把驱动交回的列值（nil / []byte / string）规整成字节。
func configColumn(value any) ([]byte, error) {
	switch v := value.(type) {
	case nil:
		return nil, nil
	case []byte:
		return v, nil
	case string:
		return []byte(v), nil
	default:
		return nil, fmt.Errorf("store: cannot scan config column of type %T", value)
	}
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

// Empty 报告这批增量是否无事可写。
func (b TrafficBatch) Empty() bool {
	return len(b.Users) == 0 && len(b.Clients) == 0 && len(b.PortMappings) == 0
}
