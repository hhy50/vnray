package access

import (
	"context"
	"testing"

	"github.com/hhy50/vnray/internal/eventbus"
	"github.com/hhy50/vnray/internal/store"
)

// eventClientStore 只实现客户端事件路径用到的方法，其余方法不会在本测试里被调到。
type eventClientStore struct {
	store.Store
	row     store.ClientBinding
	existed bool
}

func (s *eventClientStore) SetClient(context.Context, store.ClientBinding) error { return nil }

func (s *eventClientStore) GetClient(context.Context, string) (store.ClientBinding, bool, error) {
	return s.row, s.existed, nil
}

func (s *eventClientStore) SetClientServerConfig(context.Context, string, store.ClientConfig) error {
	return nil
}

func (s *eventClientStore) DeleteClient(context.Context, string) (bool, error) {
	deleted := s.existed
	s.existed = false
	return deleted, nil
}

func (s *eventClientStore) DeleteClientTraffic(context.Context, string) (bool, error) {
	return false, nil
}

// TestClientEventsPublishOnWritePaths 断言客户端注册与运维配置的每条写路径
// 成功后各发布一次事件，删除时带 Deleted 标记。
func TestClientEventsPublishOnWritePaths(t *testing.T) {
	st := &eventClientStore{row: store.ClientBinding{Key: "edge", Type: store.ClientTypeProxy}, existed: true}
	b := NewClients(st)

	var got []eventbus.ClientEvent
	b.WatchClient(func(e eventbus.ClientEvent) { got = append(got, e) })

	if err := b.SetClient(context.Background(), st.row); err != nil {
		t.Fatalf("set client: %v", err)
	}
	if err := b.SaveClientServerConfig(context.Background(), "edge", store.ClientConfig{}); err != nil {
		t.Fatalf("save server config: %v", err)
	}
	if err := b.UpdateClientServerConfig(context.Background(), "edge", func(cfg store.ClientConfig) (store.ClientConfig, error) {
		return cfg, nil
	}); err != nil {
		t.Fatalf("update server config: %v", err)
	}
	deleted, err := b.DeleteClient(context.Background(), "edge")
	if err != nil || !deleted {
		t.Fatalf("delete client: deleted=%v err=%v", deleted, err)
	}

	want := []eventbus.ClientEvent{
		{Key: "edge"},
		{Key: "edge"},
		{Key: "edge"},
		{Key: "edge", Deleted: true},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d events, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("event %d: got %+v want %+v", i, got[i], want[i])
		}
	}
}

// TestUserEventPublishOnSave 断言用户写路径发布的事件载荷与落库内容一致。
func TestUserEventPublishOnSave(t *testing.T) {
	b := NewUsers(&slowUserStore{})

	var got []eventbus.UserEvent
	b.Watch(func(c eventbus.UserEvent) { got = append(got, c) })

	u := store.UserBinding{Key: "alice", Protocol: store.ProtocolVNV1,
		Name: "Alice", Client: "edge", Status: store.UserEnabled}
	if err := b.SaveUser(context.Background(), u); err != nil {
		t.Fatalf("save user: %v", err)
	}
	if len(got) != 1 || got[0].Key != "alice" || got[0].Name != "Alice" || got[0].Deleted {
		t.Fatalf("unexpected events: %+v", got)
	}
}
