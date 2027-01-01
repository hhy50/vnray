package server_test

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	embedded "github.com/hhy50/vnray/client"
	"github.com/hhy50/vnray/internal/authkey"
	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/userclient"
	"github.com/hhy50/vnray/server"
)

func TestSessionUserKey(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	key := authkey.Generate()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			defer conn.Close()
			_, _ = io.Copy(conn, conn)
		}
	}()
	ready := make(chan *server.Session, 4)
	cfg := server.Config{Addr: "127.0.0.1:0", UserAddr: "127.0.0.1:0", AuthKey: key, OnConnect: func(s *server.Session) error { ready <- s; return nil }}
	start := func() *server.Server {
		s, err := server.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Start(ctx); err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := start()
	defer func() { _ = s.Stop(ctx) }()
	connect := func(name string) *server.Session {
		c := embedded.Config{Server: s.Addr(), Group: "amos-agent", Name: name, Key: key, AllowTCP: func(host string, p int) bool { return name == "one" && host == "127.0.0.1" && p == port }}
		go func() { _ = embedded.Serve(ctx, c) }()
		select {
		case v := <-ready:
			return v
		case <-time.After(4 * time.Second):
			t.Fatal("agent offline")
			return nil
		}
	}
	dial := func(secret string, want bool) *userclient.Client {
		c, err := userclient.DialDirect(ctx, s.UserAddr(), protocol.UserAuthRequest{Key: secret})
		if (err == nil) != want || ctx.Err() != nil {
			t.Fatalf("want success=%v: %v", want, err)
		}
		return c
	}
	one := connect("one")
	two := connect("two")
	first := one.UserKey()
	if s.UserAddr() == s.Addr() || s.UserAddr() == "" {
		t.Fatal("missing separate user listener")
	}
	if c, err := userclient.DialDirect(ctx, s.Addr(), protocol.UserAuthRequest{Key: first}); err == nil {
		c.Close()
		t.Fatal("user connected to device listener")
	}
	if err := embedded.Serve(ctx, embedded.Config{Server: s.UserAddr(), Group: "amos-agent", Name: "wrong", Key: key}); err == nil || ctx.Err() != nil {
		t.Fatal("device was not rejected by user listener", err)
	}
	if first == "" || first == key || first == two.UserKey() {
		t.Fatal("invalid key")
	}
	dest := protocol.Address{Host: "127.0.0.1", Port: uint16(port)}
	other := dial(two.UserKey(), true)
	defer other.Close()
	if c, err := other.Forward(dest); err == nil {
		c.Close()
		t.Fatal("wrong device")
	}
	u := dial(first, true)
	defer u.Close()
	conn, err := u.Forward(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err = conn.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	var b [2]byte
	if _, err = io.ReadFull(conn, b[:]); err != nil || string(b[:]) != "ok" {
		t.Fatal("echo", err)
	}
	next := connect("one")
	select {
	case <-u.Done():
	case <-time.After(4 * time.Second):
		t.Fatal("existing peer not revoked")
	}
	if next.UserKey() == first {
		t.Fatal("reused key")
	}
	dial(first, false)
	fresh := dial(next.UserKey(), true)
	fresh.Close()
	if err = s.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	s = start()
	after := connect("one")
	if after.UserKey() == next.UserKey() {
		t.Fatal("key survived restart")
	}
	dial(next.UserKey(), false)
	dial(after.UserKey(), true).Close()
}
