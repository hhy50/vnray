package access

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/hhy50/vnray/internal/authkey"
	"github.com/hhy50/vnray/internal/eventbus"
	"github.com/hhy50/vnray/internal/logging"
	"github.com/hhy50/vnray/internal/store"
)

// dbTimeout 是单次读库/写库的最长等待；热路径上的查询不能卡住握手太久。
const dbTimeout = 5 * time.Second

// userCacheTTL 是凭据点查缓存的存活期。热路径（入站认证）每连接查一次用户表，
// 远程库下延迟可观；缓存期间配置变更经写路径失效兜底，最多滞后一个 TTL。
const userCacheTTL = 2 * time.Minute

const userCacheCapacity = 4096

// queryCtx 返回带超时的操作上下文。
func queryCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, dbTimeout)
}

// userCacheEntry 缓存一行点查结果；found 为 false 缓存"未注册"的负结果，
// 避免陌生 key 反复打库。
type userCacheEntry struct {
	binding store.UserBinding
	found   bool
}

// Users 是用户绑定表的访问服务：写直达持久层并在成功后发布事件，
// 凭据点查走短 TTL 缓存。
type Users struct {
	store       store.Store
	events      eventbus.Bus[eventbus.UserEvent]
	cache       *lruCache[userCacheEntry]
	writeMu     sync.Mutex
	controlKeys map[authkey.ID]authkey.Key
}

// NewUsers 打开用户绑定访问服务；存储打不开由调用方在装配期处理。
func NewUsers(st store.Store) *Users {
	return &Users{store: st, cache: newLRUCache[userCacheEntry](userCacheCapacity, userCacheTTL)}
}

// Watch 注册用户变更监听；须在服务启动前调用。
func (u *Users) Watch(fn func(eventbus.UserEvent)) { u.events.Subscribe(fn) }

// LookupUser 按 store 的中性记录返回一条用户绑定（插件等外部消费者用）。
// 走 userCacheTTL 缓存：入站认证每连接一次点查，远程库下是唯一热路径；
// 配置变更由写路径 invalidate 兜底，绕过 Users 的直写最迟滞后一个 TTL。
func (u *Users) LookupUser(parent context.Context, p store.Protocol, key string) (store.UserBinding, bool) {
	ctx, cancel := queryCtx(parent)
	defer cancel()
	cacheKey := userCacheKey(p, key)
	for attempt := 0; ; attempt++ {
		entry, ok, version := u.cache.get(cacheKey)
		if ok {
			return entry.binding, entry.found
		}
		row, found, err := u.store.GetUser(ctx, p, key)
		if err != nil {
			logging.Warn("access: get user failed", "protocol", p, "err", err)
			return store.UserBinding{}, false
		}
		// 写入使在途旧查询失效；重读一次即可，持续写入时不该把这次查询拖成打库风暴。
		if u.cache.put(cacheKey, userCacheEntry{binding: row, found: found}, version) || attempt > 0 {
			return row, found
		}
	}
}

// ListUsers 返回全部用户的 store 中性记录（插件等外部消费者用）。
func (u *Users) ListUsers(parent context.Context) ([]store.UserBinding, error) {
	ctx, cancel := queryCtx(parent)
	defer cancel()
	return u.store.ListUsers(ctx)
}

// Snapshot 返回全部用户；读库失败只告警并返回空表。
func (u *Users) Snapshot(parent context.Context) []store.UserBinding {
	rows, err := u.ListUsers(parent)
	if err != nil {
		logging.Warnf("access: list users: %v", err)
		return nil
	}
	return rows
}

// SaveUser 新增或覆盖一条用户记录：先落库，成功后发布事件。
func (u *Users) SaveUser(parent context.Context, b store.UserBinding) error {
	u.writeMu.Lock()
	defer u.writeMu.Unlock()
	ctx, cancel := queryCtx(parent)
	defer cancel()
	return u.writeLocked(ctx, b)
}

// UpdateUser 在同一把写锁内读取、修改并写回一条用户记录：管理台按字段提交（改限速、
// 换规则、改密码）时不会互相覆盖。记录不存在时以 (protocol, key) 起手，即新增语义。
func (u *Users) UpdateUser(parent context.Context, p store.Protocol, key string, mutate func(*store.UserBinding) error) (store.UserBinding, error) {
	u.writeMu.Lock()
	defer u.writeMu.Unlock()
	ctx, cancel := queryCtx(parent)
	defer cancel()
	cur := store.UserBinding{Key: key, Protocol: p}
	if row, ok, err := u.store.GetUser(ctx, p, key); err != nil {
		return store.UserBinding{}, err
	} else if ok {
		cur = row
	}
	if err := mutate(&cur); err != nil {
		return store.UserBinding{}, err
	}
	if err := u.writeLocked(ctx, cur); err != nil {
		return store.UserBinding{}, err
	}
	return cur, nil
}

// writeLocked 校验并写入一条绑定，成功后发布事件；调用方必须持 writeMu。
func (u *Users) writeLocked(ctx context.Context, b store.UserBinding) error {
	if b.Key == "" || b.Client == "" {
		return fmt.Errorf("access: binding requires user_key and client")
	}
	if b.Protocol == "" {
		b.Protocol = store.ProtocolVNV1
	}
	if b.Name == "" {
		return fmt.Errorf("access: binding requires name")
	}
	if !b.Status.Valid() {
		return fmt.Errorf("access: binding status must be 0 or 1, got %d", int(b.Status))
	}
	if b.Protocol == store.ProtocolVNV1 {
		u.controlKeys = nil
	}
	if err := u.store.SetUser(ctx, b); err != nil {
		u.cache.invalidate(userCacheKey(b.Protocol, b.Key))
		return err
	}
	u.cache.invalidate(userCacheKey(b.Protocol, b.Key))
	u.events.Publish(eventbus.UserEvent{Protocol: b.Protocol, Key: b.Key, Name: b.Name,
		Status: b.Status, Client: b.Client, Config: b.Config})
	return nil
}

// DeleteUser 删除一条用户记录。
func (u *Users) DeleteUser(parent context.Context, p store.Protocol, key string) (bool, error) {
	u.writeMu.Lock()
	defer u.writeMu.Unlock()
	ctx, cancel := queryCtx(parent)
	defer cancel()
	if p == store.ProtocolVNV1 {
		u.controlKeys = nil
	}
	deleted, err := u.store.DeleteUser(ctx, p, key)
	u.cache.invalidate(userCacheKey(p, key))
	if err != nil {
		return false, err
	}
	if deleted {
		u.events.Publish(eventbus.UserEvent{Protocol: p, Key: key, Deleted: true})
		// 已提交的删除须完成清理，即使请求随后断开。
		cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(ctx), dbTimeout)
		defer cleanupCancel()
		if _, err := u.store.DeleteUserTraffic(cleanupCtx, p, key); err != nil {
			logging.Warnf("access: delete user traffic: %v", err)
		}
	}
	return deleted, nil
}

// userCacheKey 把 (Protocol, Key) 拼成缓存索引键；NUL 分隔避免拼接歧义。
func userCacheKey(p store.Protocol, key string) string { return string(p) + "\x00" + key }

// LookupControlKey 按公开标识查询启用的 vn-v1 控制连接密钥。
func (u *Users) LookupControlKey(ctx context.Context, id authkey.ID) (authkey.Key, error) {
	u.writeMu.Lock()
	defer u.writeMu.Unlock()
	if u.controlKeys == nil {
		rows, err := u.ListUsers(ctx)
		if err != nil {
			return authkey.Key{}, err
		}
		u.controlKeys = make(map[authkey.ID]authkey.Key)
		for _, row := range rows {
			if row.Protocol == store.ProtocolVNV1 && row.Status == store.UserEnabled && row.Key != "" {
				key := authkey.UserKey(row.Key)
				u.controlKeys[key.ID()] = key
			}
		}
	}
	key, ok := u.controlKeys[id]
	if !ok {
		return authkey.Key{}, errTransportKeyNotRegistered
	}
	return key, nil
}
