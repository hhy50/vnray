package store

import "time"

// ServiceSettingsInitializedKey 是旧版服务配置初始化标记；统一初始化时清理。
const ServiceSettingsInitializedKey = "initialized"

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

type ClientBinding struct {
	ID           uint64     `gorm:"column:id;primaryKey;autoIncrement"`
	Key          string     `gorm:"column:client_key;size:255;not null;uniqueIndex"`
	Type         ClientType `gorm:"column:client_type;size:32;not null"`
	Config       string     `gorm:"column:config;type:text"`
	ServerConfig string     `gorm:"column:server_config;type:text"`
	CreatedAt    time.Time  `gorm:"column:created_at"`
	UpdatedAt    time.Time  `gorm:"column:updated_at"`
}

// UserBinding 是用户绑定表的 GORM 模型：身份是 (protocol, user_key)。
type UserBinding struct {
	ID        uint64     `gorm:"column:id;primaryKey;autoIncrement"`
	Key       string     `gorm:"column:user_key;size:128;not null;uniqueIndex:idx_user_identity"`
	Protocol  Protocol   `gorm:"column:protocol;size:32;not null;uniqueIndex:idx_user_identity"`
	Name      string     `gorm:"column:name;size:128;not null"`
	Status    UserStatus `gorm:"column:status;not null"`
	Client    string     `gorm:"column:client;size:255;not null"`
	Config    UserConfig `gorm:"column:config;type:text"`
	CreatedAt time.Time  `gorm:"column:created_at"`
	UpdatedAt time.Time  `gorm:"column:updated_at"`
}

// AuthKeyModel 是 auth_keys 表的 GORM 模型：auth_key（共享密钥）唯一，scope 是范围 key。
type AuthKeyModel struct {
	ID        uint64    `gorm:"column:id;primaryKey;autoIncrement"`
	Key       string    `gorm:"column:auth_key;size:255;not null;uniqueIndex"`
	Scope     string    `gorm:"column:scope;size:255;not null"`
	CreatedAt time.Time `gorm:"column:created_at"`
	UpdatedAt time.Time `gorm:"column:updated_at"`
}

// ClientTrafficModel 是 client_traffic 表的 GORM 模型：客户端名即主键。
type ClientTrafficModel struct {
	Key       string    `gorm:"column:client_key;size:255;primaryKey"`
	Up        int64     `gorm:"column:up_bytes;not null"`
	Down      int64     `gorm:"column:down_bytes;not null"`
	UpdatedAt time.Time `gorm:"column:updated_at"`
}

type userTrafficModel struct {
	Protocol  string    `gorm:"column:protocol;size:32;primaryKey"`
	Key       string    `gorm:"column:user_key;size:128;primaryKey"`
	Up        int64     `gorm:"column:up_bytes;not null"`
	Down      int64     `gorm:"column:down_bytes;not null"`
	UpdatedAt time.Time `gorm:"column:updated_at"`
}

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

// serviceSettingsModel 是 vn_service_settings 表的一行：一段运行时配置。
// 整份配置按段拆成多行（public_host / heartbeat / vless …），写一段只动一行。
type serviceSettingsModel struct {
	Key       string    `gorm:"column:setting_key;primaryKey;size:64"`
	Value     string    `gorm:"column:setting_value;type:text"`
	UpdatedAt time.Time `gorm:"column:updated_at"`
}

func (serviceSettingsModel) TableName() string { return "vn_service_settings" }

func (ClientBinding) TableName() string { return "vn_client_bindings" }

func (UserBinding) TableName() string { return "vn_user_bindings" }

func (AuthKeyModel) TableName() string { return "vn_auth_keys" }

func (ClientTrafficModel) TableName() string { return "vn_client_traffic" }

func (PortMapping) TableName() string { return "vn_port_mappings" }

func (userTrafficModel) TableName() string { return "vn_user_traffic" }

func (m AuthKeyModel) toAuthKey() AuthKey {
	return AuthKey{ID: m.ID, Key: m.Key, Scope: m.Scope, CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt}
}
