package core

import (
	"bytes"
	"context"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hhy50/vnray/internal/access"
	"github.com/hhy50/vnray/internal/authkey"
	"github.com/hhy50/vnray/internal/client"
	"github.com/hhy50/vnray/internal/config"
	"github.com/hhy50/vnray/internal/dispatch"
	"github.com/hhy50/vnray/internal/inbound"
	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/rule"
	"github.com/hhy50/vnray/internal/store"
	"github.com/hhy50/vnray/internal/transport"
	"github.com/hhy50/vnray/internal/userclient"
)

func TestPunchDirect(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	st := testStore(t)
	users := access.NewUsers(st)
	account := store.UserBinding{Protocol: store.ProtocolVNV1, Key: authkey.Generate(), Name: "visitor", Client: "default:edge", Status: store.UserEnabled}
	if err := users.SaveUser(ctx, account); err != nil {
		t.Fatal(err)
	}
	clients := access.NewClients(st)
	rules := loadRuleSet(ctx, st)
	if err := rules.SaveRule(ctx, rule.NameDefault, rule.Rule{Reject: []string{"blocked.example"}}); err != nil {
		t.Fatal(err)
	}
	sessions := transport.NewSessionManager()
	cfg := config.DefaultServer()
	cfg.Server.Listen = "127.0.0.1:0"
	cfg.Server.Auth.Key = authkey.Generate()
	svc := NewConnectorServiceWith(&cfg, sessions, clients, nil)
	svc.SetRules(rules)
	svc.punch = &punchBroker{addr: "127.0.0.1:0", users: users}
	svc.punch.watch(clients, rules)
	if err := svc.punch.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer svc.punch.Drain(context.Background())
	if err := svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer svc.Drain(context.Background())
	plugin := inbound.NewVNRayUserPlugin(st, inbound.VNRayUserDependencies{Events: sessions, Bindings: users, Clients: sessions})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	if err := plugin.Enable(ctx, map[string]string{"port": strconv.Itoa(port)}); err != nil {
		t.Fatal(err)
	}
	defer plugin.Drain(context.Background())
	req := protocol.UserAuthRequest{Key: account.Key}
	mustReject := func(request protocol.UserAuthRequest, reason string) {
		t.Helper()
		u, err := userclient.DialDirect(ctx, addr, request)
		if err == nil {
			_ = u.Close()
			t.Fatal("unexpected direct connection")
		}
		if !strings.Contains(err.Error(), reason) {
			t.Fatalf("got %v, want %q", err, reason)
		}
	}
	mustReject(protocol.UserAuthRequest{Key: "wrong"}, "")
	mustReject(req, "online client")
	dispatcher := dispatch.NewDefaultDispatcher(nil, "direct", dispatch.NewDirectOutbound("direct"))
	c, err := client.DialContext(ctx, svc.Addr(), dispatcher, client.DialOptions{Auth: client.AuthOptions{Key: cfg.Server.Auth.Key}, Info: protocol.ClientInfo{Group: "default", Name: "edge"}})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- c.ServeContext(ctx) }()
	defer func() {
		_ = c.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(3 * time.Second):
			t.Error("client did not shut down")
		}
	}()
	u, err := userclient.DialDirect(ctx, addr, req)
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	if _, err := u.Forward(protocol.Address{Host: "blocked.example", Port: 443}); err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Fatalf("missing rule rejection: %v", err)
	}
	t.Run("UDP", func(t *testing.T) {
		target, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer target.Close()
		packets, err := u.ForwardUDP(ctx, protocol.Address{Host: "127.0.0.1", Port: uint16(target.LocalAddr().(*net.UDPAddr).Port)})
		if err != nil {
			t.Fatal(err)
		}
		defer packets.Close()
		timeout := time.AfterFunc(5*time.Second, func() { _ = packets.Close() })
		defer timeout.Stop()
		_ = target.SetDeadline(time.Now().Add(3 * time.Second))
		for _, want := range [][]byte{[]byte("first"), bytes.Repeat([]byte{7}, 4096)} {
			if err := packets.WritePacket(want); err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, len(want)+1)
			n, from, err := target.ReadFrom(buf)
			if err != nil || !bytes.Equal(buf[:n], want) {
				t.Fatalf("UDP target received %d bytes: %v", n, err)
			}
			if _, err := target.WriteTo(buf[:n], from); err != nil {
				t.Fatal(err)
			}
			got, err := packets.ReadPacket()
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("UDP echo received %d bytes: %v", len(got), err)
			}
		}
	})
	host, targetPort := startEcho(t)
	dest := protocol.Address{Host: host, Port: uint16(targetPort)}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			stream, err := u.ForwardContext(ctx, dest)
			if err != nil {
				t.Error(err)
				return
			}
			defer stream.Close()
			if path := stream.RemoteAddr().Network(); path != "udp" && path != "tcp" {
				t.Errorf("expected direct DCUtR transport, got %q", path)
			}
			_ = stream.SetDeadline(time.Now().Add(5 * time.Second))
			data := bytes.Repeat([]byte{byte(i), 42}, 32000)
			if _, err := stream.Write(data); err != nil {
				t.Error(err)
				return
			}
			_ = stream.Close()
			response, err := io.ReadAll(stream)
			if err != nil || !bytes.Equal(response, data) {
				t.Errorf("stream %d, echo %d: %v", i, len(response), err)
			}
		}()
	}
	wg.Wait()
	if err := rules.SaveRule(ctx, rule.NameDefault, rule.Rule{Reject: []string{"*"}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-u.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("rule change did not revoke peer")
	}
	account.Config.UpLimit = 1024
	if err := users.SaveUser(ctx, account); err != nil {
		t.Fatal(err)
	}
	mustReject(req, "limits require relay")
	account.Status = store.UserDisabled
	if err := users.SaveUser(ctx, account); err != nil {
		t.Fatal(err)
	}
	mustReject(req, "")
}
