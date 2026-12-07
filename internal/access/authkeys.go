package access

import (
	"context"
	"crypto/subtle"
	"errors"
	"sync"

	"github.com/hhy50/vnray/internal/authkey"
	"github.com/hhy50/vnray/internal/logging"
	"github.com/hhy50/vnray/internal/store"
)

var errTransportKeyNotRegistered = errors.New("transport key not registered")

type authKeyEntry struct {
	key   authkey.Key
	scope string
}

// AuthKeys 是接入密钥（范围 key）的访问服务：全量驻留内存索引，
// 握手路径按 ID 点查，不打库。
type AuthKeys struct {
	store store.Store

	mu     sync.RWMutex
	loaded bool
	byID   map[authkey.ID]authKeyEntry
	// Invalid legacy rows still disable configuration-file fallback.
	rows map[string]struct{}
}

// NewAuthKeys 打开接入密钥访问服务；索引在首次查询时惰性加载。
func NewAuthKeys(st store.Store) *AuthKeys {
	return &AuthKeys{store: st}
}

func (a *AuthKeys) invalidateLocked() {
	a.loaded = false
	a.byID = nil
	a.rows = nil
}

// ReloadAuthKeys replaces the index from storage, rejecting authentication on failure.
func (a *AuthKeys) ReloadAuthKeys(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.loadLocked(ctx)
}

func (a *AuthKeys) loadLocked(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	keys, err := a.store.ListAuthKeys(ctx)
	if err != nil {
		a.invalidateLocked()
		return err
	}
	byID := make(map[authkey.ID]authKeyEntry, len(keys))
	rows := make(map[string]struct{}, len(keys))
	for _, entry := range keys {
		rows[entry.Key] = struct{}{}
		key, err := authkey.Parse(entry.Key)
		if err == nil {
			byID[key.ID()] = authKeyEntry{key: key, scope: entry.Scope}
		}
	}
	a.byID = byID
	a.rows = rows
	a.loaded = true
	return nil
}

// lock returns with RLock held on success, including after a cold load.
func (a *AuthKeys) lock(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		a.mu.RLock()
		if a.loaded {
			return nil
		}
		a.mu.RUnlock()
		a.mu.Lock()
		var err error
		if !a.loaded {
			err = a.loadLocked(ctx)
		}
		a.mu.Unlock()
		if err != nil {
			return err
		}
	}
}

// SetAuthKey 新增或按密钥覆盖一条接入密钥（同一密钥换范围即覆盖）。
// 密钥唯一，范围 key 不做唯一约束——允许多把密钥共用一个范围。
func (a *AuthKeys) SetAuthKey(parent context.Context, key, scope string) error {
	parsed, err := authkey.Parse(key)
	if err != nil {
		return err
	}
	if err := store.ValidateAuthScope(scope); err != nil {
		return err
	}
	ctx, cancel := queryCtx(parent)
	defer cancel()
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.loaded {
		if err := a.loadLocked(ctx); err != nil {
			return err
		}
	}
	if err := a.store.SetAuthKey(ctx, store.AuthKey{Key: key, Scope: scope}); err != nil {
		a.invalidateLocked()
		return err
	}
	a.rows[key] = struct{}{}
	a.byID[parsed.ID()] = authKeyEntry{key: parsed, scope: scope}
	return nil
}

// DeleteAuthKey 删除一条接入密钥。
func (a *AuthKeys) DeleteAuthKey(parent context.Context, key string) (bool, error) {
	ctx, cancel := queryCtx(parent)
	defer cancel()
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.loaded {
		if err := a.loadLocked(ctx); err != nil {
			return false, err
		}
	}
	deleted, err := a.store.DeleteAuthKey(ctx, key)
	if err != nil {
		a.invalidateLocked()
		return false, err
	}
	delete(a.rows, key)
	if parsed, err := authkey.Parse(key); err == nil {
		delete(a.byID, parsed.ID())
	}
	return deleted, nil
}

// AuthKeySnapshot 返回按密钥升序排列的全部密钥；读库失败只告警并返回空表。
func (a *AuthKeys) AuthKeySnapshot(parent context.Context) []store.AuthKey {
	ctx, cancel := queryCtx(parent)
	defer cancel()
	keys, err := a.store.ListAuthKeys(ctx)
	if err != nil {
		logging.Warnf("access: list auth keys: %v", err)
		return nil
	}
	return keys
}

// MatchClientAuthKey 按索引校验密钥与范围；索引加载失败时拒绝配置文件回退。
func (a *AuthKeys) MatchClientAuthKey(ctx context.Context, clientName, key string) (configured, ok bool) {
	if err := a.lock(ctx); err != nil {
		return true, false
	}
	defer a.mu.RUnlock()
	if len(a.rows) == 0 {
		return false, false
	}
	parsed, err := authkey.Parse(key)
	if err != nil {
		return true, false
	}
	entry, found := a.byID[parsed.ID()]
	return true, found && subtle.ConstantTimeCompare(entry.key[:], parsed[:]) == 1 && store.ScopeMatches(entry.scope, clientName)
}

// LookupTransportKey resolves a key without falling back when storage fails.
func (a *AuthKeys) LookupTransportKey(ctx context.Context, id authkey.ID) (authkey.Key, bool, error) {
	if err := a.lock(ctx); err != nil {
		return authkey.Key{}, true, err
	}
	defer a.mu.RUnlock()
	if entry, found := a.byID[id]; found {
		return entry.key, true, nil
	}
	if len(a.rows) != 0 {
		return authkey.Key{}, true, errTransportKeyNotRegistered
	}
	return authkey.Key{}, false, nil
}
