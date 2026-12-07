package access

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hhy50/vnray/internal/config"
	"github.com/hhy50/vnray/internal/eventbus"
	"github.com/hhy50/vnray/internal/logging"
	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/store"
	"github.com/hhy50/vnray/internal/transport"
)

// clientCacheTTL 是客户端运维配置的缓存存活期：客户端握手每连接查一次，远程库下
// 延迟可观；配置变更经写路径失效兜底，最多滞后一个 TTL。
const clientCacheTTL = 2 * time.Minute

const clientCacheCapacity = 4096

// Clients 是客户端注册记录的访问服务：写直达持久层并在成功后发布事件，
// 运维配置点查走短 TTL 缓存，并负责把分层配置下发给在线客户端。
type Clients struct {
	store        store.Store
	events       eventbus.Bus[eventbus.ClientEvent]
	globalClient atomic.Pointer[protocol.ClientConfig]
	// cache 只存服务端下发的 ServerConfig 解析结果；客户端每次上报的 Config 列不参与，
	// 否则每个连接一次的上报写入都会把缓存冲掉。
	cache   *lruCache[store.ClientConfig]
	writeMu sync.Mutex
}

// NewClients 打开客户端记录访问服务；存储打不开由调用方在装配期处理。
func NewClients(st store.Store) *Clients {
	return &Clients{store: st, cache: newLRUCache[store.ClientConfig](clientCacheCapacity, clientCacheTTL)}
}

// WatchClient 注册客户端注册记录变更监听；须在服务启动前调用。
func (c *Clients) WatchClient(fn func(eventbus.ClientEvent)) { c.events.Subscribe(fn) }

// settings 返回客户端运维配置（日志级别、并发、下发映射）；命中缓存时不读库。
// 未登记的结果不缓存：走到这里的都是已认证客户端，而且"上报写入补建行"不该被旧的
// 未登记状态挡住。
func (c *Clients) settings(ctx context.Context, clientKey string) (store.ClientConfig, bool, error) {
	value, ok, version := c.cache.get(clientKey)
	if ok {
		return value, true, nil
	}
	row, found, err := c.store.GetClient(ctx, clientKey)
	if err != nil {
		return store.ClientConfig{}, false, err
	}
	if !found {
		return store.ClientConfig{}, false, nil
	}
	parsed := store.ParseClientConfig(row.ServerConfig)
	c.cache.put(clientKey, parsed, version)
	return parsed, true, nil
}

// SetClient 新增或全量覆盖客户端注册记录；单列变更使用对应的 Save 方法。
func (c *Clients) SetClient(parent context.Context, b store.ClientBinding) error {
	if b.Key == "" {
		return fmt.Errorf("access: client binding requires client_key")
	}
	if b.Type == "" {
		b.Type = store.ClientTypeProxy
	}
	if b.Key == transport.LocalClientName && b.Type != store.ClientTypeLocal {
		return fmt.Errorf("access: %q is reserved for the server proxy", transport.LocalClientName)
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	ctx, cancel := queryCtx(parent)
	defer cancel()
	// 先写库再失效：反序会让并发读在窗口内缓存旧值，且版本号已递增使该旧值活过整个 TTL。
	if err := c.store.SetClient(ctx, b); err != nil {
		c.cache.invalidate(b.Key)
		return err
	}
	c.cache.invalidate(b.Key)
	c.events.Publish(eventbus.ClientEvent{Key: b.Key})
	return nil
}

// LookupClient 返回一条客户端注册记录；不存在或读库失败时 ok 为 false。
func (c *Clients) LookupClient(parent context.Context, clientKey string) (store.ClientBinding, bool) {
	ctx, cancel := queryCtx(parent)
	defer cancel()
	row, ok, err := c.store.GetClient(ctx, clientKey)
	if err != nil {
		logging.Warnf("access: get client %s: %v", clientKey, err)
		return store.ClientBinding{}, false
	}
	if !ok {
		return store.ClientBinding{}, false
	}
	return row, true
}

// SaveClientReportedConfig 把客户端上报的配置快照写进 config 列：记录不存在时按
// proxy 类型补一条。ServerConfig 是服务端下发的运维值，不受上报影响。
func (c *Clients) SaveClientReportedConfig(parent context.Context, clientKey, reported string) error {
	if clientKey == transport.LocalClientName {
		return fmt.Errorf("access: %q is reserved for the server proxy", clientKey)
	}
	ctx, cancel := queryCtx(parent)
	defer cancel()
	return c.store.SetClientReportedConfig(ctx, clientKey, reported)
}

// SaveClientServerConfig 更新运维配置，不覆盖并发上报的客户端快照。
func (c *Clients) SaveClientServerConfig(parent context.Context, clientKey, settings string) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	ctx, cancel := queryCtx(parent)
	defer cancel()
	if clientKey == transport.LocalClientName {
		row, ok, err := c.store.GetClient(ctx, clientKey)
		if err != nil {
			return err
		}
		if !ok || row.Type != store.ClientTypeLocal {
			return fmt.Errorf("access: %q is reserved for the server proxy", clientKey)
		}
	}
	if err := c.store.SetClientServerConfig(ctx, clientKey, settings); err != nil {
		c.cache.invalidate(clientKey)
		return err
	}
	c.cache.invalidate(clientKey)
	c.events.Publish(eventbus.ClientEvent{Key: clientKey})
	return nil
}

// UpdateClientServerConfig 在同一写锁内读取、修改并保存运维配置，保留客户端上报列。
func (c *Clients) UpdateClientServerConfig(parent context.Context, clientKey string, mutate func(string) (string, error)) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	ctx, cancel := queryCtx(parent)
	defer cancel()
	row, found, err := c.store.GetClient(ctx, clientKey)
	if err != nil {
		return err
	}
	if clientKey == transport.LocalClientName && (!found || row.Type != store.ClientTypeLocal) {
		return fmt.Errorf("access: %q is reserved for the server proxy", clientKey)
	}
	next, err := mutate(row.ServerConfig)
	if err != nil {
		return err
	}
	if err := c.store.SetClientServerConfig(ctx, clientKey, next); err != nil {
		c.cache.invalidate(clientKey)
		return err
	}
	c.cache.invalidate(clientKey)
	c.events.Publish(eventbus.ClientEvent{Key: clientKey})
	return nil
}

// DeleteClient 删除一条客户端注册记录。
func (c *Clients) DeleteClient(parent context.Context, clientKey string) (bool, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	ctx, cancel := queryCtx(parent)
	defer cancel()
	deleted, err := c.store.DeleteClient(ctx, clientKey)
	if err != nil {
		return false, err
	}
	c.cache.invalidate(clientKey)
	if deleted {
		if _, err := c.store.DeleteClientTraffic(ctx, clientKey); err != nil {
			logging.Warnf("access: delete client traffic: %v", err)
		}
		c.events.Publish(eventbus.ClientEvent{Key: clientKey, Deleted: true})
	}
	return deleted, nil
}

// ClientSnapshot 返回按 client_key 升序排列的全部客户端；读库失败只告警并返回空表。
func (c *Clients) ClientSnapshot(parent context.Context) []store.ClientBinding {
	ctx, cancel := queryCtx(parent)
	defer cancel()
	rows, err := c.store.ListClients(ctx)
	if err != nil {
		logging.Warnf("access: list clients: %v", err)
		return nil
	}
	return rows
}

// SetGlobalClientConfig 更新全局继承值，调用方在落库成功后推送在线客户端。
func (c *Clients) SetGlobalClientConfig(settings config.GlobalClientSettings) {
	global := &protocol.ClientConfig{}
	for _, h := range settings.CustomHosts {
		global.CustomHosts = append(global.CustomHosts, protocol.CustomHost{Domain: h.Domain, IP: h.IP})
	}
	for _, m := range settings.IPMaps {
		global.IPMaps = append(global.IPMaps, protocol.IPMap{From: m.From, To: m.To})
	}
	c.globalClient.Store(global)
}

// pushConfigFor 在已取得的本客户端配置之上叠加全局继承值。
func (c *Clients) pushConfigFor(local protocol.ClientConfig) protocol.PushConfig {
	push := protocol.PushConfig{ClientConfig: local}
	global := c.globalClient.Load()
	if global != nil {
		push.GlobalConfig = protocol.ClientConfig{
			CustomHosts: slices.Clone(global.CustomHosts),
			IPMaps:      slices.Clone(global.IPMaps),
		}
	}
	return push
}

// ClientRuntime 一次点查取回握手与配置下发要用的全部客户端参数。这三项同源同表，
// 分开取就是每项各查一次库，而握手处在连接建立路径上；运维配置走缓存。
func (c *Clients) ClientRuntime(parent context.Context, clientKey string) store.ClientRuntime {
	ctx, cancel := queryCtx(parent)
	defer cancel()
	settings, found, err := c.settings(ctx, clientKey)
	if err != nil {
		logging.Warn("access: get client runtime", "client", clientKey, "err", err)
	}
	var local protocol.ClientConfig
	var rt store.ClientRuntime
	if found {
		local = protocol.ClientConfig{CustomHosts: settings.CustomHosts, IPMaps: settings.IPMaps}
		rt.LogLevel, rt.Concurrency = settings.LogLevel, settings.Concurrency
	}
	rt.Push = c.pushConfigFor(local)
	return rt
}

// PushClientConfig 串行发送最新分层快照，避免并发保存时旧快照晚到。
func (c *Clients) PushClientConfig(parent context.Context, client *transport.Session) error {
	ctx, cancel := queryCtx(parent)
	defer cancel()
	return c.PushClientConfigContext(ctx, client)
}

// PushClientConfigContext 在调用方期限内推送客户端的最新配置。
func (c *Clients) PushClientConfigContext(ctx context.Context, client *transport.Session) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var readErr error
	err := client.SendPushConfigContext(ctx, func() protocol.PushConfig {
		settings, _, err := c.settings(ctx, client.Info().ClientKey())
		if err != nil {
			readErr = err
			// 读取失败不能发布默认配置或清除已有并发上限。
			cancel()
			return protocol.PushConfig{}
		}
		client.SetClientConcurrency(settings.Concurrency)
		return c.pushConfigFor(protocol.ClientConfig{CustomHosts: settings.CustomHosts, IPMaps: settings.IPMaps})
	})
	if readErr != nil {
		return readErr
	}
	return err
}
