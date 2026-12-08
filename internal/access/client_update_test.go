package access

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/hhy50/vnray/internal/store"
)

func TestClientConfigUpdatesPreserveConcurrentFieldsAndReports(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, "sqlite", filepath.Join(t.TempDir(), "clients.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	b := NewClients(st)
	seed := store.ParseClientConfig(`{"count":0,"log_level":"debug"}`)
	if err := b.SetClient(ctx, store.ClientBinding{Key: "edge", Config: "reported-v1", ServerConfig: seed}); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	const updates = 32
	for range updates {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := b.UpdateClientServerConfig(ctx, "edge", func(cfg store.ClientConfig) (store.ClientConfig, error) {
				cfg.Concurrency++
				return cfg, nil
			}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		if err := b.SaveClientReportedConfig(ctx, "edge", "reported-v2"); err != nil {
			t.Error(err)
		}
	}()
	close(start)
	wg.Wait()
	client, ok, err := st.GetClient(ctx, "edge")
	if err != nil || !ok {
		t.Fatalf("client found=%v err=%v", ok, err)
	}
	if client.ServerConfig.Concurrency != updates || client.ServerConfig.LogLevel != "debug" || client.Config != "reported-v2" {
		t.Fatalf("concurrent edits lost fields or report: %+v", client)
	}
	encoded, err := json.Marshal(client.ServerConfig)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["count"] != float64(0) {
		t.Fatalf("未识别的键在读改写中丢失: %s", encoded)
	}
}

func TestClientConfigUpdateCancelsReadBeforeMutation(t *testing.T) {
	st := &canceledClientStore{entered: make(chan struct{})}
	b := NewClients(st)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- b.UpdateClientServerConfig(ctx, "edge", func(store.ClientConfig) (store.ClientConfig, error) {
			t.Error("canceled read reached mutation")
			return store.ClientConfig{}, nil
		})
	}()
	select {
	case <-st.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("configuration read did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("update error = %v, want canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("configuration update ignored cancellation")
	}
}

func TestClientConfigMutationErrorDoesNotWrite(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, "sqlite", filepath.Join(t.TempDir(), "clients.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	b := NewClients(st)
	if err := b.SaveClientServerConfig(ctx, "edge", store.ClientConfig{LogLevel: "debug"}); err != nil {
		t.Fatal(err)
	}
	rejected := errors.New("invalid configuration")
	if err := b.UpdateClientServerConfig(ctx, "edge", func(store.ClientConfig) (store.ClientConfig, error) {
		return store.ClientConfig{}, rejected
	}); !errors.Is(err, rejected) {
		t.Fatalf("mutation error = %v", err)
	}
	client, ok, err := st.GetClient(ctx, "edge")
	if err != nil || !ok || client.ServerConfig.LogLevel != "debug" {
		t.Fatalf("rejected mutation changed client: %+v found=%v err=%v", client, ok, err)
	}
}
