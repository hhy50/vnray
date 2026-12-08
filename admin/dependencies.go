package admin

import (
	"context"

	"github.com/hhy50/vnray/internal/eventbus"
	"github.com/hhy50/vnray/internal/monitor"
	"github.com/hhy50/vnray/internal/plugin"
	"github.com/hhy50/vnray/internal/store"
	"github.com/hhy50/vnray/internal/transport"
)

// MonitoringReader 只暴露监控查询，不管理采样与持久化生命周期。
type MonitoringReader interface {
	HostJSON() ([]byte, error)
	UsersJSON(context.Context, monitor.Query) ([]byte, error)
}

// TrafficReader 提供管理面展示所需的流量快照。
type TrafficReader interface {
	ListUserTraffic(context.Context) ([]store.UserTraffic, error)
	ListClientTraffic(context.Context) ([]store.ClientTraffic, error)
}

// PluginRegistry 提供管理面所需的插件查询与状态变更发布能力。
type PluginRegistry interface {
	List() []plugin.Status
	Get(string) (plugin.Plugin, error)
	NotifyPlugin(name string, action eventbus.PluginAction)
}

// MappingSettings 提供端口映射的提交与运行态发布入口。
type MappingSettings interface {
	List(context.Context) ([]store.PortMapping, error)
	Save(context.Context, store.PortMapping) error
	Update(context.Context, uint64, func(*store.PortMapping) error) (store.PortMapping, bool, error)
	Delete(context.Context, uint64) (bool, error)
}

// MappingStatus 提供端口映射监听状态。
type MappingStatus interface {
	ListeningIDs() map[uint64]bool
}

// UserBindings 提供管理面所需的用户操作。
type UserBindings interface {
	Snapshot(context.Context) []store.UserBinding
	LookupUser(context.Context, store.Protocol, string) (store.UserBinding, bool)
	UpdateUser(context.Context, store.Protocol, string, func(*store.UserBinding) error) (store.UserBinding, error)
	DeleteUser(context.Context, store.Protocol, string) (bool, error)
}

// ClientBindings 提供管理面所需的客户端操作。
type ClientBindings interface {
	ClientSnapshot(context.Context) []store.ClientBinding
	LookupClient(context.Context, string) (store.ClientBinding, bool)
	SaveClientServerConfig(context.Context, string, store.ClientConfig) error
	UpdateClientServerConfig(context.Context, string, func(store.ClientConfig) (store.ClientConfig, error)) error
	PushClientConfig(context.Context, *transport.Session) error
}

// AuthKeyBindings 提供管理面所需的接入密钥操作。
type AuthKeyBindings interface {
	AuthKeySnapshot(context.Context) []store.AuthKey
	SetAuthKey(context.Context, string, string) error
	DeleteAuthKey(context.Context, string) (bool, error)
}
