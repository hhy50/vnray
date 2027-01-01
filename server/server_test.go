package server_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hhy50/vnray/internal/authkey"
	"github.com/hhy50/vnray/internal/client"
	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/server"
)

func TestDeviceAuthKey(t *testing.T) {
	const addr = "127.0.0.1:0"
	for _, key := range []string{"", "invalid"} {
		if _, err := server.New(server.Config{Addr: addr, AuthKey: key}); err == nil {
			t.Fatal("invalid key accepted")
		}
	}
	key := authkey.Generate()
	s, err := server.New(server.Config{Addr: addr, AuthKey: key})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.Stop(ctx); err != nil {
			t.Error(err)
		}
	}()
	for i, tc := range []struct {
		key string
		ok  bool
	}{{key, true}, {authkey.Generate(), false}} {
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		c, err := client.DialContext(ctx, s.Addr(), nil, client.DialOptions{Auth: client.AuthOptions{Key: tc.key}, Info: protocol.ClientInfo{Group: "devices", Name: "a"}})
		cancel()
		if c != nil {
			defer c.Close()
		}
		if (err == nil) != tc.ok || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("case %d: %v", i, err)
		}
	}
}
