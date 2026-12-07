package eventbus

import (
	"github.com/hhy50/vnray/internal/store"
)

// UserEvent 描述一条用户绑定的一次变更；Deleted 为 true 时其余字段无意义。
type UserEvent struct {
	Protocol store.Protocol
	Key      string
	Name     string
	Status   store.UserStatus
	Client   string
	Config   store.UserConfig
	Deleted  bool
}

// ClientEvent 描述一条客户端注册记录的一次变更；Deleted 为 true 时只有 Key 有意义。
type ClientEvent struct {
	Key     string
	Deleted bool
}

// PluginAction 是插件状态变更的种类。
type PluginAction string

const (
	// PluginEnabled 表示插件已成功启用。
	PluginEnabled PluginAction = "enabled"
	// PluginDisabled 表示插件已成功停用。
	PluginDisabled PluginAction = "disabled"
	// PluginPortsChanged 表示插件的监听端口已成功变更。
	PluginPortsChanged PluginAction = "ports_changed"
	// PluginTLSChanged 表示插件的 TLS 参数已成功变更。
	PluginTLSChanged PluginAction = "tls_changed"
)

// PluginEvent 描述一次插件运行状态变更。
type PluginEvent struct {
	Name   string
	Action PluginAction
}
