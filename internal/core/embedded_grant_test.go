package core

import (
	"bytes"
	"context"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hhy50/vnray/internal/authkey"
	"github.com/hhy50/vnray/internal/client"
	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/userclient"
)

func newTestGrantServer(t *testing.T) (*EmbeddedServer, *EmbeddedSession) {
	t.Helper()
	key := authkey.Generate()
	ready := make(chan *EmbeddedSession, 1)
	s, err := NewEmbeddedServer(EmbeddedConfig{
		Addr: "127.0.0.1:0", UserAddr: "127.0.0.1:0",
		AuthKey:   key,
		OnConnect: func(v *EmbeddedSession) error { ready <- v; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- client.ServeEmbedded(ctx, client.EmbeddedConfig{
			Server: s.Addr(), Key: key, Group: "test", Name: "device",
			AllowTCP: func(h string, p int) bool { return h == "127.0.0.1" },
		})
	}()
	t.Cleanup(func() {
		cancel()
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := s.Stop(shutdown); err != nil {
			t.Error(err)
		}
		select {
		case <-done:
		case <-shutdown.Done():
			t.Error("embedded client leaked")
		}
	})
	select {
	case v := <-ready:
		return s, v
	case err := <-done:
		t.Fatal("client failed", err)
	case <-time.After(5 * time.Second):
		t.Fatal("client did not register")
	}
	return nil, nil
}

func TestEmbeddedGrantKeysAndLifetime(t *testing.T) {
	s, device := newTestGrantServer(t)
	keys := map[string]bool{device.UserKey(): true}
	for range 32 {
		g, err := s.GrantDevice("test", "device", time.Second)
		if err != nil || keys[g.UserKey()] {
			t.Fatal("grant key reused", err)
		}
		keys[g.UserKey()] = true
		var accepted atomic.Int32
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				if g.claim() {
					accepted.Add(1)
				}
			})
		}
		wg.Wait()
		if accepted.Load() != 1 {
			t.Fatal("grant accepted more than once")
		}
		_ = g.Close()
		if !g.IsClosed() || device.IsClosed() {
			t.Fatal("revocation closed wrong session")
		}
	}
	expiring, err := s.GrantDevice("test", "device", 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-expiring.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("unclaimed key did not expire")
	}
	if _, ok := s.users.lookup(authkey.UserKey(expiring.UserKey()).ID()); ok {
		t.Fatal("expired key is still usable")
	}
	pending, err := s.GrantDevice("test", "device", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = device.Close()
	select {
	case <-pending.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("device disconnect did not revoke grant")
	}
}

func TestDeviceGrantMultiplePortsAndRevocation(t *testing.T) {
	s, device := newTestGrantServer(t)
	host, port := startEcho(t)
	g, err := s.GrantDevice("test", "device", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	req := protocol.UserAuthRequest{Key: g.UserKey()}
	u, err := userclient.DialDirect(ctx, s.UserAddr(), req)
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	if replay, err := userclient.DialDirect(ctx, s.UserAddr(), req); err == nil {
		_ = replay.Close()
		t.Fatal("single-use grant replayed")
	}
	otherHost, otherPort := startEcho(t)
	other, err := u.ForwardContext(ctx, protocol.Address{Host: otherHost, Port: uint16(otherPort)})
	if err != nil {
		t.Fatal("second device port denied", err)
	}
	_ = other.Close()
	for _, dest := range []protocol.Address{
		{Host: "localhost", Port: uint16(port)},
		{Host: "127.0.0.2", Port: uint16(port)},
	} {
		if stream, err := u.ForwardContext(ctx, dest); err == nil {
			_ = stream.Close()
			t.Fatal("agent allowed an unauthorized host")
		}
	}
	dest := protocol.Address{Host: host, Port: uint16(port)}
	if udp, err := u.ForwardUDP(ctx, dest); err == nil {
		_ = udp.Close()
		t.Fatal("TCP-only agent accepted UDP")
	}
	stream, err := u.ForwardContext(ctx, dest)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if path := stream.RemoteAddr().Network(); path != "udp" && path != "tcp" {
		t.Fatalf("expected direct QUIC or TCP, got %q", path)
	}
	_ = stream.SetDeadline(time.Now().Add(5 * time.Second))
	data := bytes.Repeat([]byte{0, 255, 42}, 10000)
	if _, err := stream.Write(data); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(data))
	if _, err := io.ReadFull(stream, got); err != nil || !bytes.Equal(data, got) {
		t.Fatal("direct bytes corrupted", err)
	}
	timer := time.NewTimer(time.Until(g.grant.expires) + 20*time.Millisecond)
	defer timer.Stop()
	select {
	case <-g.Done():
		t.Fatal("claimed grant expired during active session")
	case <-timer.C:
	}
	_ = g.Close()
	select {
	case <-u.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("revocation did not terminate direct peer")
	}
	if _, err := stream.Read(make([]byte, 1)); err == nil {
		t.Fatal("revoked stream remained open")
	}
	if device.IsClosed() {
		t.Fatal("device disconnected")
	}
	if _, err := s.GrantDevice("test", "device", 2*time.Minute); err == nil {
		t.Fatal("unbounded TTL accepted")
	}
	if _, err := s.GrantDevice("test", "missing", time.Second); err == nil {
		t.Fatal("offline client accepted")
	}
}

func TestEmbeddedReconnectAfterBlockedForward(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	key := authkey.Generate()
	ready := make(chan *EmbeddedSession, 2)
	s, err := NewEmbeddedServer(EmbeddedConfig{Addr: "127.0.0.1:0", UserAddr: "127.0.0.1:0", AuthKey: key,
		OnConnect: func(v *EmbeddedSession) error { ready <- v; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		stop, finish := context.WithTimeout(context.Background(), 4*time.Second)
		defer finish()
		if err := s.Stop(stop); err != nil {
			t.Error(err)
		}
	}()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	target := protocol.Address{Host: "127.0.0.1", Port: uint16(ln.Addr().(*net.TCPAddr).Port)}
	cfg := client.EmbeddedConfig{Server: s.Addr(), Key: key, Group: "amos-agent", Name: "device",
		AllowTCP: func(h string, p int) bool { return h == target.Host && p == int(target.Port) }}
	for attempt := range 2 {
		done := make(chan error, 1)
		go func() { done <- client.ServeEmbedded(ctx, cfg) }()
		var device *EmbeddedSession
		select {
		case device = <-ready:
		case err := <-done:
			t.Fatalf("registration %d: %v", attempt, err)
		case <-time.After(4 * time.Second):
			t.Fatal("device did not register")
		}
		grant, err := s.GrantDevice(cfg.Group, cfg.Name, 10*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		u, err := userclient.DialDirect(ctx, s.UserAddr(), protocol.UserAuthRequest{Key: grant.UserKey()})
		if err != nil {
			t.Fatal(err)
		}
		defer u.Close()
		link, err := u.ForwardContext(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		defer link.Close()
		server, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer server.Close()
		writer := make(chan error, 1)
		go func() {
			data := make([]byte, 65536)
			for {
				if _, e := server.Write(data); e != nil {
					writer <- e
					return
				}
			}
		}()
		link.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, err := io.ReadFull(link, make([]byte, 1024)); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-writer:
			t.Fatalf("forward failed early: %v", err)
		case <-time.After(200 * time.Millisecond):
		}
		if err := device.Close(); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("old session blocked ServeEmbedded and prevented reconnect")
		}
		select {
		case <-writer:
		case <-time.After(2 * time.Second):
			t.Fatal("device socket leaked")
		}
		select {
		case <-u.Done():
		case <-time.After(2 * time.Second):
			t.Fatal("user session survived control disconnect")
		}
	}
}
