package access

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/hhy50/vnray/internal/authkey"
	"github.com/hhy50/vnray/internal/config"
	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/store"
	"github.com/hhy50/vnray/internal/tcp"
	"github.com/hhy50/vnray/internal/transport"
)

// pushTestSession 只实现配置下发开流所需的最小接口，让推送测试不必起真实连接。
type pushTestSession struct {
	tcp.Session
	closed chan struct{}
	open   func(context.Context) (tcp.Stream, error)
}

func (s *pushTestSession) CloseChan() <-chan struct{} { return s.closed }

func (s *pushTestSession) OpenStreamContext(ctx context.Context) (tcp.Stream, error) {
	return s.open(ctx)
}

// TestManagementReadPaths 覆盖管理面入口的只读与全局配置方法。这些方法此前
// 只被 admin 的跨包测试间接调用，access 包自身的覆盖率里是零。
func TestManagementReadPaths(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, "sqlite", filepath.Join(t.TempDir(), "management.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	users, clients, authKeys := NewUsers(st), NewClients(st), NewAuthKeys(st)
	for _, key := range []string{"alice", "bob"} {
		if err := users.SaveUser(ctx, store.UserBinding{
			Protocol: store.ProtocolVNV1, Key: key, Name: key,
			Client: "default:edge", Status: store.UserEnabled,
		}); err != nil {
			t.Fatal(err)
		}
	}
	keys := []string{authkey.Generate(), authkey.Generate()}
	for _, key := range keys {
		if err := authKeys.SetAuthKey(ctx, key, "*"); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"default:edge", "team:edge"} {
		if err := clients.SetClient(ctx, store.ClientBinding{Key: name}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("user snapshot", func(t *testing.T) {
		rows := users.Snapshot(ctx)
		if len(rows) != 2 {
			t.Fatalf("user snapshot has %d rows, want 2", len(rows))
		}
	})
	t.Run("client snapshot", func(t *testing.T) {
		rows := clients.ClientSnapshot(ctx)
		if len(rows) != 2 {
			t.Fatalf("client snapshot has %d rows, want 2", len(rows))
		}
	})
	t.Run("lookup client", func(t *testing.T) {
		row, ok := clients.LookupClient(ctx, "team:edge")
		if !ok || row.Key != "team:edge" {
			t.Fatalf("LookupClient = %+v, %v", row, ok)
		}
		if _, ok := clients.LookupClient(ctx, "missing"); ok {
			t.Fatal("missing client reported as found")
		}
	})
	t.Run("auth key snapshot", func(t *testing.T) {
		rows := authKeys.AuthKeySnapshot(ctx)
		if len(rows) != 2 {
			t.Fatalf("auth key snapshot has %d rows, want 2", len(rows))
		}
	})
	t.Run("push client config", func(t *testing.T) {
		backend := &pushTestSession{
			closed: make(chan struct{}),
			open: func(context.Context) (tcp.Stream, error) {
				return nil, errors.New("stream unavailable")
			},
		}
		session := transport.NewSession(backend, "test", protocol.ClientInfo{Group: "default", Name: "edge"})
		if err := clients.PushClientConfig(ctx, session); err == nil {
			t.Fatal("push over failed stream returned nil")
		}
	})
	t.Run("global client config", func(t *testing.T) {
		clients.SetGlobalClientConfig(config.GlobalClientSettings{
			CustomHosts: []config.CustomHost{{Domain: "global.route", IP: "10.0.0.1"}},
			IPMaps:      []config.IPMap{{From: "192.168.1.0", To: "10.0.0.0"}},
		})
		push := clients.pushConfigFor(protocol.ClientConfig{})
		if len(push.GlobalConfig.CustomHosts) != 1 || push.GlobalConfig.CustomHosts[0].Domain != "global.route" {
			t.Fatalf("global hosts = %+v", push.GlobalConfig.CustomHosts)
		}
		if len(push.GlobalConfig.IPMaps) != 1 || push.GlobalConfig.IPMaps[0].From != "192.168.1.0" {
			t.Fatalf("global ip maps = %+v", push.GlobalConfig.IPMaps)
		}
	})
}
