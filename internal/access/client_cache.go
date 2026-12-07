package access

import (
	"context"
	"time"

	"github.com/hhy50/vnray/internal/store"
)

// clientCacheTTL 是客户端运维配置的缓存存活期：客户端握手每连接查一次，远程库下
// 延迟可观；配置变更经写路径失效兜底，最多滞后一个 TTL。
const clientCacheTTL = 2 * time.Minute

const clientCacheCapacity = 4096

// clientSettingsEntry 缓存客户端记录的运维配置解析结果。
type clientSettingsEntry struct {
	key      string
	settings store.ClientConfig
	expires  time.Time
}

// clientSettings 返回客户端运维配置（日志级别、并发、下发映射）；命中缓存时不读库。
// 只缓存服务端下发的 ServerConfig，客户端每次上报的 Config 列不参与，否则每个连接
// 一次的上报写入都会把缓存冲掉。未登记的结果不缓存：走到这里的都是已认证客户端，
// 而且"上报写入补建行"不该被旧的未登记状态挡住。
func (b *Bindings) clientSettings(ctx context.Context, clientKey string) (store.ClientConfig, bool, error) {
	b.clientCacheMu.Lock()
	if e, ok := b.clientCache[clientKey]; ok {
		entry := e.Value.(clientSettingsEntry)
		if time.Now().Before(entry.expires) {
			b.clientLRU.MoveToFront(e)
			b.clientCacheMu.Unlock()
			return entry.settings, true, nil
		}
		delete(b.clientCache, clientKey)
		b.clientLRU.Remove(e)
	}
	version := b.clientVersion
	b.clientCacheMu.Unlock()

	row, found, err := b.store.GetClient(ctx, clientKey)
	if err != nil {
		return store.ClientConfig{}, false, err
	}
	if !found {
		return store.ClientConfig{}, false, nil
	}
	settings := store.ParseClientConfig(row.ServerConfig)
	b.cacheClientSettings(clientKey, settings, version)
	return settings, true, nil
}

// cacheClientSettings 把一次点查结果写进缓存；写入使在途旧查询失效。
func (b *Bindings) cacheClientSettings(key string, settings store.ClientConfig, version uint64) {
	b.clientCacheMu.Lock()
	defer b.clientCacheMu.Unlock()
	if version != b.clientVersion {
		return
	}
	value := clientSettingsEntry{key: key, settings: settings, expires: time.Now().Add(clientCacheTTL)}
	if e, ok := b.clientCache[key]; ok {
		e.Value = value
		b.clientLRU.MoveToFront(e)
		return
	}
	if len(b.clientCache) >= clientCacheCapacity {
		oldest := b.clientLRU.Back()
		delete(b.clientCache, oldest.Value.(clientSettingsEntry).key)
		b.clientLRU.Remove(oldest)
	}
	b.clientCache[key] = b.clientLRU.PushFront(value)
}

// invalidateClient 在写路径上摘掉一条缓存，保证运维配置变更即时生效。
func (b *Bindings) invalidateClient(clientKey string) {
	b.clientCacheMu.Lock()
	defer b.clientCacheMu.Unlock()
	b.clientVersion++
	if e, ok := b.clientCache[clientKey]; ok {
		delete(b.clientCache, clientKey)
		b.clientLRU.Remove(e)
	}
}
