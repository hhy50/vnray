package access

import (
	"context"
	"sync"
	"testing"

	"github.com/hhy50/vnray/internal/store"
)

// blockingSetClientStore 在 SetClient 写库处停住，用来确定性地构造
// "失效已发生（旧实现）/尚未失效（新实现）但库里还是旧值" 的并发窗口。
type blockingSetClientStore struct {
	store.Store
	mu      sync.Mutex
	row     store.ClientBinding
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *blockingSetClientStore) GetClient(context.Context, string) (store.ClientBinding, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.row, true, nil
}

func (s *blockingSetClientStore) SetClient(_ context.Context, b store.ClientBinding) error {
	s.once.Do(func() { close(s.entered) })
	<-s.release
	s.mu.Lock()
	s.row = b
	s.mu.Unlock()
	return nil
}

// TestSetClientInvalidatesAfterWrite 盯住缓存失效时序：写库之前失效会让并发读
// 把旧值重新缓存，且版本号已递增，旧值会活过整个 TTL。
func TestSetClientInvalidatesAfterWrite(t *testing.T) {
	ctx := context.Background()
	st := &blockingSetClientStore{
		row:     store.ClientBinding{Key: "edge", ServerConfig: store.ClientConfig{LogLevel: "info"}},
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	clients := NewClients(st)
	if got := clients.ClientRuntime(ctx, "edge").Settings.LogLevel; got != "info" {
		t.Fatalf("seed log level = %q, want info", got)
	}

	done := make(chan error, 1)
	go func() {
		done <- clients.SetClient(ctx, store.ClientBinding{Key: "edge", ServerConfig: store.ClientConfig{LogLevel: "debug"}})
	}()
	<-st.entered

	// 写库被阻塞时读到的仍是旧值；此时它是否被缓存决定了最终结果。
	if got := clients.ClientRuntime(ctx, "edge").Settings.LogLevel; got != "info" {
		t.Fatalf("read during write = %q, want info", got)
	}
	close(st.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := clients.ClientRuntime(ctx, "edge").Settings.LogLevel; got != "debug" {
		t.Fatalf("stale value survived write: got %q, want debug", got)
	}
}
