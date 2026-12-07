package access

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/hhy50/vnray/internal/store"
)

type delayedUserStore struct {
	store.Store
	mu      sync.Mutex
	row     store.UserBinding
	found   bool
	read    chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *delayedUserStore) GetUser(context.Context, store.Protocol, string) (store.UserBinding, bool, error) {
	s.mu.Lock()
	row, found := s.row, s.found
	s.mu.Unlock()
	s.once.Do(func() {
		if s.read != nil {
			close(s.read)
			<-s.release
		}
	})
	return row, found, nil
}

func (s *delayedUserStore) SetUser(_ context.Context, row store.UserBinding) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.row, s.found = row, true
	return nil
}

func (s *delayedUserStore) DeleteUser(context.Context, store.Protocol, string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	found := s.found
	s.found = false
	return found, nil
}

func (s *delayedUserStore) DeleteUserTraffic(context.Context, store.Protocol, string) (bool, error) {
	return false, nil
}

func TestUserCacheDoesNotRestoreInvalidatedAccess(t *testing.T) {
	for _, deletion := range []bool{false, true} {
		t.Run(fmt.Sprint(deletion), func(t *testing.T) {
			st := &delayedUserStore{
				row:   store.UserBinding{Key: "alice", Protocol: store.ProtocolVNV1, Name: "Alice", Client: "edge", Status: store.UserEnabled},
				found: true, read: make(chan struct{}), release: make(chan struct{}),
			}
			b := NewUsers(st)
			done := make(chan bool, 1)
			go func() {
				u, ok := b.LookupUser(context.Background(), store.ProtocolVNV1, "alice")
				done <- ok && u.Status == store.UserEnabled
			}()
			select {
			case <-st.read:
			case <-time.After(2 * time.Second):
				t.Fatal("lookup did not reach storage")
			}
			if deletion {
				if _, err := b.DeleteUser(context.Background(), store.ProtocolVNV1, "alice"); err != nil {
					t.Fatal(err)
				}
			} else if err := b.SaveUser(context.Background(), store.UserBinding{Key: "alice", Protocol: store.ProtocolVNV1, Name: "Alice", Client: "edge", Status: store.UserDisabled}); err != nil {
				t.Fatal(err)
			}
			close(st.release)
			select {
			case active := <-done:
				if active {
					t.Fatal("in-flight read restored revoked access")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("lookup did not finish")
			}
			if u, ok := b.LookupUser(context.Background(), store.ProtocolVNV1, "alice"); ok && u.Status == store.UserEnabled {
				t.Fatal("stale access remained cached")
			}
		})
	}
}

func TestUserCacheBoundsAndExpiration(t *testing.T) {
	c := newLRUCache[userCacheEntry](userCacheCapacity, userCacheTTL)
	for i := range userCacheCapacity + 100 {
		_, _, version := c.get(fmt.Sprint(i))
		c.put(fmt.Sprint(i), userCacheEntry{}, version)
	}
	if len(c.index) != userCacheCapacity || c.order.Len() != userCacheCapacity {
		t.Fatalf("cache grew past capacity: %d/%d", len(c.index), c.order.Len())
	}
	if _, ok := c.index["0"]; ok {
		t.Fatal("oldest entry was not evicted")
	}
	key := fmt.Sprint(userCacheCapacity + 99)
	e := c.index[key]
	value := e.Value.(lruEntry[userCacheEntry])
	value.expires = time.Now().Add(-time.Second)
	e.Value = value
	if _, ok, _ := c.get(key); ok {
		t.Fatal("expired entry was reused")
	}
	if len(c.index) != userCacheCapacity-1 {
		t.Fatal("expired entry was not removed")
	}
}

// TestLRUCacheVersionRejectsStalePut 断言写路径递增版本号后，在途查询的回填被丢弃。
func TestLRUCacheVersionRejectsStalePut(t *testing.T) {
	c := newLRUCache[int](8, time.Minute)
	_, _, version := c.get("k")
	c.invalidate("k")
	if c.put("k", 1, version) {
		t.Fatal("stale put must be rejected after invalidate")
	}
	if _, ok, _ := c.get("k"); ok {
		t.Fatal("stale value must not be cached")
	}
	if _, _, next := c.get("k"); !c.put("k", 1, next) {
		t.Fatal("fresh put must be accepted")
	}
}
