package inbound

// export_test.go 提供外部测试包（inbound_test）观察插件内部投影的只读入口。
// 这些方法只存在于测试构建里，生产代码不带诊断口。

import (
	"github.com/hhy50/vnray/internal/identity"
	"github.com/hhy50/vnray/internal/store"
)

// UUIDRoutes 返回按 (协议, uuid) 排序的路由列表。
func (p *V2RayPlugin) UUIDRoutes() []UUIDRoute { return p.uuidRoutes() }

// AccountLimits 返回账号当前的上下行限速（字节/秒；0 = 不限速）。
func (p *V2RayPlugin) AccountLimits(proto store.Protocol, account string) (up, down int64) {
	if p.inbound(proto) == nil || p.limits == nil {
		return 0, 0
	}
	pair := p.limits.Pair(identity.Identity{Protocol: string(proto), Key: account})
	return pair.Up.Rate(), pair.Down.Rate()
}

// AccountLimits 返回 ss 账号当前的上下行限速（字节/秒；0 = 不限速）。
func (p *SSPlugin) AccountLimits(account string) (up, down int64) {
	if p.limits == nil {
		return 0, 0
	}
	pair := p.limits.Pair(identity.Identity{Protocol: string(store.ProtocolSS), Key: account})
	return pair.Up.Rate(), pair.Down.Rate()
}
