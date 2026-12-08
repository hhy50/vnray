package access

import (
	"context"
	"sync"
	"testing"

	"github.com/hhy50/vnray/internal/store"
)

// countingClientStore 统计客户端记录的点查次数，并模拟运维配置写入。
type countingClientStore struct {
	store.Store
	mu    sync.Mutex
	row   store.ClientBinding
	found bool
	reads int
}

func (s *countingClientStore) GetClient(context.Context, string) (store.ClientBinding, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	return s.row, s.found, nil
}

func (s *countingClientStore) SetClientServerConfig(_ context.Context, key string, settings store.ClientConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.row.Key, s.row.ServerConfig, s.found = key, settings, true
	return nil
}

func (s *countingClientStore) SetClientReportedConfig(_ context.Context, key, reported string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.row.Key, s.row.Config, s.found = key, reported, true
	return nil
}

func (s *countingClientStore) readsSoFar() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

// TestClientRuntimeCachesUntilServerConfigChanges 断言握手参数走缓存，且只有运维配置
// 变更才失效——客户端每次连接都会上报快照，那条写路径不能冲掉缓存。
func TestClientRuntimeCachesUntilServerConfigChanges(t *testing.T) {
	st := &countingClientStore{
		row:   store.ClientBinding{Key: "default:edge", Type: store.ClientTypeProxy, ServerConfig: store.ClientConfig{LogLevel: "debug", Concurrency: 2}},
		found: true,
	}
	b := NewClients(st)
	ctx := context.Background()

	rt := b.ClientRuntime(ctx, "default:edge")
	if rt.Settings.LogLevel != "debug" || rt.Settings.Concurrency != 2 {
		t.Fatalf("runtime = %+v", rt)
	}
	b.ClientRuntime(ctx, "default:edge")
	if got := st.readsSoFar(); got != 1 {
		t.Fatalf("缓存未命中：读了 %d 次库", got)
	}

	if err := b.SaveClientReportedConfig(ctx, "default:edge", `{"reported":true}`); err != nil {
		t.Fatal(err)
	}
	b.ClientRuntime(ctx, "default:edge")
	if got := st.readsSoFar(); got != 1 {
		t.Fatalf("上报快照写入冲掉了缓存：读了 %d 次库", got)
	}

	if err := b.SaveClientServerConfig(ctx, "default:edge", store.ClientConfig{LogLevel: "warn", Concurrency: 5}); err != nil {
		t.Fatal(err)
	}
	rt = b.ClientRuntime(ctx, "default:edge")
	if rt.Settings.LogLevel != "warn" || rt.Settings.Concurrency != 5 {
		t.Fatalf("运维配置变更未生效: %+v", rt)
	}
	if got := st.readsSoFar(); got != 2 {
		t.Fatalf("失效后应重读一次，实际 %d 次", got)
	}
}

// TestClientRuntimeDoesNotCacheMiss 断言未登记的客户端不被缓存：上报写入补建行之后
// 必须立刻读到，而不是被旧的"未登记"状态挡住。
func TestClientRuntimeDoesNotCacheMiss(t *testing.T) {
	st := &countingClientStore{}
	b := NewClients(st)
	ctx := context.Background()

	if rt := b.ClientRuntime(ctx, "ghost"); rt.Settings.LogLevel != "" || rt.Settings.Concurrency != 0 {
		t.Fatalf("未登记客户端 runtime = %+v", rt)
	}
	b.ClientRuntime(ctx, "ghost")
	if got := st.readsSoFar(); got != 2 {
		t.Fatalf("未登记结果不该缓存，实际读了 %d 次库", got)
	}
}
