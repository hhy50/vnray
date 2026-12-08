package store

import (
	"context"
)

// Store 是用户绑定与客户端注册两张表的持久化契约；实现必须并发安全，Close 可重复调用。
type Store interface {
	// SetUser 新增或按 (Protocol, Key) 覆盖一条用户记录；覆盖时保留 ID 与 CreatedAt。
	SetUser(ctx context.Context, b UserBinding) error
	// GetUser 按 (Protocol, Key) 读取一条用户记录；不存在时 ok 为 false。
	GetUser(ctx context.Context, p Protocol, key string) (UserBinding, bool, error)
	// DeleteUser 删除一条用户记录；不存在时返回 false。
	DeleteUser(ctx context.Context, p Protocol, key string) (bool, error)
	// ListUsers 返回全部用户记录，按 (Protocol, Key) 升序。
	ListUsers(ctx context.Context) ([]UserBinding, error)

	// SetClient 新增或按 Key 覆盖一条客户端记录；覆盖时保留 ID 与 CreatedAt。
	SetClient(ctx context.Context, b ClientBinding) error
	// SetClientReportedConfig 只更新客户端上报列，缺少记录时创建 proxy 客户端。
	SetClientReportedConfig(ctx context.Context, key, reported string) error
	// SetClientServerConfig 只更新运维配置列，保留客户端上报快照。
	SetClientServerConfig(ctx context.Context, key string, settings ClientConfig) error
	// GetClient 按 Key 读取一条客户端记录；不存在时 ok 为 false。
	GetClient(ctx context.Context, key string) (ClientBinding, bool, error)
	// DeleteClient 删除一条客户端记录；不存在时返回 false。
	DeleteClient(ctx context.Context, key string) (bool, error)
	// ListClients 返回全部客户端记录，按 Key 升序。
	ListClients(ctx context.Context) ([]ClientBinding, error)

	// SetAuthKey 新增或按 Key 覆盖一条接入密钥；覆盖时保留 ID 与 CreatedAt。
	SetAuthKey(ctx context.Context, k AuthKey) error
	// GetAuthKey 按 Key 读取一条接入密钥；不存在时 ok 为 false。
	GetAuthKey(ctx context.Context, key string) (AuthKey, bool, error)
	// DeleteAuthKey 删除一条接入密钥；不存在时返回 false。
	DeleteAuthKey(ctx context.Context, key string) (bool, error)
	// ListAuthKeys 返回全部接入密钥，按 Key 升序。
	ListAuthKeys(ctx context.Context) ([]AuthKey, error)

	// GetPlugin 读取一个插件的持久状态；不存在时 ok 为 false。
	GetPlugin(ctx context.Context, name string) (PluginState, bool, error)
	// SetPlugin 新增或按 Name 覆盖一个插件的状态。
	SetPlugin(ctx context.Context, s PluginState) error
	// ListPlugins 返回全部插件的状态，按 Name 升序。
	ListPlugins(ctx context.Context) ([]PluginState, error)

	// GetServiceSettings 读取全部运行时配置段：段名 → 原文（标量存原文，复合段存 JSON）。
	GetServiceSettings(ctx context.Context) (map[string]string, error)
	// SetServiceSettings 按段写入运行时配置：只动给定段，其它段保持原值；空值删除该段。
	SetServiceSettings(ctx context.Context, values map[string]string) error

	// AddUserTraffic 把一次增量累加进用户流量表（无则新建）；两个增量都为 0 时不写库。
	AddUserTraffic(ctx context.Context, p Protocol, key string, up, down int64) error
	// ListUserTraffic 返回全部用户流量记录。
	ListUserTraffic(ctx context.Context) ([]UserTraffic, error)
	// DeleteUserTraffic 删除一条用户流量记录；不存在时返回 false。
	DeleteUserTraffic(ctx context.Context, p Protocol, key string) (bool, error)

	// AddClientTraffic 把一次增量累加进客户端流量表（无则新建）。
	AddClientTraffic(ctx context.Context, key string, up, down int64) error
	// ListClientTraffic 返回全部客户端流量记录。
	ListClientTraffic(ctx context.Context) ([]ClientTraffic, error)
	// DeleteClientTraffic 删除一条客户端流量记录；不存在时返回 false。
	DeleteClientTraffic(ctx context.Context, key string) (bool, error)

	// SetPortMapping 新增或按 ID 覆盖一条端口映射规则；覆盖时保留 CreatedAt 与流量。
	// remote_port 全表唯一：与本条之外的其他行冲突时报错，由调用方提示运维。
	SetPortMapping(ctx context.Context, m PortMapping) error
	// GetPortMapping 按 ID 读取一条端口映射规则；不存在时 ok 为 false。
	GetPortMapping(ctx context.Context, id uint64) (PortMapping, bool, error)
	// DeletePortMapping 删除一条端口映射规则；不存在时返回 false。
	DeletePortMapping(ctx context.Context, id uint64) (bool, error)
	// ListPortMappings 返回全部端口映射规则，按 remote_port 升序。
	ListPortMappings(ctx context.Context) ([]PortMapping, error)
	// AddPortMappingTraffic 累加映射流量；已删除的映射不再记账，不修改配置时间。
	AddPortMappingTraffic(ctx context.Context, id uint64, up, down int64) error
	// AddTrafficBatch 在一个事务里写完一轮流量增量：逐条累加的往返次数会随用户数线性
	// 增长，SQLite 单连接下每轮落库就是成百上千次提交。
	AddTrafficBatch(ctx context.Context, batch TrafficBatch) error

	// Close 释放底层资源。
	Close() error
}
