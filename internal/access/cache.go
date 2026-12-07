package access

import (
	"container/list"
	"sync"
	"time"
)

// lruCache 是带 TTL 的 LRU 点查缓存。version 用于作废在途查询：读路径先取版本号、
// 查库、再带版本号回填，写路径递增版本号——回填时版本不符即丢弃，避免"读旧值后
// 写入已被失效的键"让旧值活过整个 TTL。零值不可用，须用 newLRUCache 构造。
type lruCache[V any] struct {
	mu       sync.Mutex
	version  uint64
	capacity int
	ttl      time.Duration
	index    map[string]*list.Element
	order    list.List
}

type lruEntry[V any] struct {
	key     string
	value   V
	expires time.Time
}

func newLRUCache[V any](capacity int, ttl time.Duration) *lruCache[V] {
	return &lruCache[V]{
		capacity: capacity,
		ttl:      ttl,
		index:    make(map[string]*list.Element),
	}
}

// get 返回未过期的缓存值与取数时的版本号；未命中时仍返回版本号供 put 校验。
func (c *lruCache[V]) get(key string) (V, bool, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.index[key]
	if !ok {
		var zero V
		return zero, false, c.version
	}
	entry := e.Value.(lruEntry[V])
	if time.Now().After(entry.expires) {
		delete(c.index, key)
		c.order.Remove(e)
		var zero V
		return zero, false, c.version
	}
	c.order.MoveToFront(e)
	return entry.value, true, c.version
}

// put 写入一条缓存；version 与当前版本不符时丢弃并返回 false。
func (c *lruCache[V]) put(key string, value V, version uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if version != c.version {
		return false
	}
	entry := lruEntry[V]{key: key, value: value, expires: time.Now().Add(c.ttl)}
	if e, ok := c.index[key]; ok {
		e.Value = entry
		c.order.MoveToFront(e)
		return true
	}
	if len(c.index) >= c.capacity {
		oldest := c.order.Back()
		delete(c.index, oldest.Value.(lruEntry[V]).key)
		c.order.Remove(oldest)
	}
	c.index[key] = c.order.PushFront(entry)
	return true
}

// invalidate 摘掉一条缓存并递增版本号，使在途查询的回填作废。
func (c *lruCache[V]) invalidate(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.version++
	if e, ok := c.index[key]; ok {
		delete(c.index, key)
		c.order.Remove(e)
	}
}
