package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hhy50/vnray/internal/protocol"
)

type testForwarder struct {
	dest chan protocol.Address
	conn net.Conn
}

func (f testForwarder) ForwardContext(_ context.Context, dest protocol.Address) (net.Conn, error) {
	f.dest <- dest
	if f.conn == nil {
		return nil, errors.New("rejected")
	}
	return f.conn, nil
}

func TestForward(t *testing.T) {
	for _, tc := range []struct {
		name string
		addr []byte
		host string
	}{
		{"domain", append([]byte{3, 8}, []byte("host.lan")...), "host.lan"},
		{"ipv4", []byte{1, 10, 0, 0, 1}, "10.0.0.1"},
		{"ipv6", append([]byte{4}, net.IPv6loopback...), "::1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local, app := net.Pipe()
			defer app.Close()
			peer, target := net.Pipe()
			defer target.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			deadline, _ := ctx.Deadline()
			_ = app.SetDeadline(deadline)
			_ = target.SetDeadline(deadline)
			f := testForwarder{dest: make(chan protocol.Address, 1), conn: peer}
			defer peer.Close()
			want := protocol.Address{Host: tc.host, Port: 443}
			done := make(chan error, 1)
			go func() {
				defer local.Close()
				done <- forward(ctx, local, f)
			}()
			mustWriteRead(t, app, []byte{5, 2, 2, 0}, []byte{5, 0})
			request := append([]byte{5, 1, 0}, tc.addr...)
			mustWriteRead(t, app, append(request, 1, 187), []byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
			select {
			case dest := <-f.dest:
				if dest != want {
					t.Fatalf("destination %+v, want %+v", dest, want)
				}
			case <-ctx.Done():
				t.Fatal("no forward")
			}
			go func() { _, _ = io.Copy(target, target) }()
			mustWriteRead(t, app, []byte("hello"), []byte("hello"))
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("cancel did not stop transfer")
			}
		})
	}
}

func mustWriteRead(t *testing.T, conn net.Conn, send, want []byte) {
	t.Helper()
	if _, err := conn.Write(send); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(want))
	if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("got %x, want %x: %v", got, want, err)
	}
}

func TestSOCKSRejectAndCancel(t *testing.T) {
	for _, tc := range []struct {
		name    string
		request []byte
		status  byte
	}{
		{"unsupported method", nil, 255},
		{"bind", []byte{5, 2, 0, 1}, 7},
		{"unsupported address", []byte{5, 1, 0, 9}, 8},
		{"zero port", []byte{5, 1, 0, 1, 127, 0, 0, 1, 0, 0}, 1},
		{"reject", []byte{5, 1, 0, 1, 127, 0, 0, 1, 0, 80}, 5},
		{"cancel", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local, app := net.Pipe()
			defer app.Close()
			_ = app.SetDeadline(time.Now().Add(3 * time.Second))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				defer local.Close()
				done <- forward(ctx, local, testForwarder{dest: make(chan protocol.Address, 1)})
			}()
			switch tc.status {
			case 255:
				mustWriteRead(t, app, []byte{5, 1, 2}, []byte{5, 255})
			case 0:
				mustWriteRead(t, app, []byte{5, 1, 0}, []byte{5, 0})
				cancel()
			default:
				mustWriteRead(t, app, []byte{5, 1, 0}, []byte{5, 0})
				mustWriteRead(t, app, tc.request, []byte{5, tc.status, 0, 1, 0, 0, 0, 0, 0, 0})
			}
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("unexpected success")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("handshake did not stop")
			}
		})
	}
}

func TestResolveConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "user.yaml")
	content := "server: 10.0.0.1:9001\nkey: file-key\nlisten: 127.0.0.1:1081\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := resolveConfig(options{configPath: path}, "env-key")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "10.0.0.1:9001" || cfg.Key != "file-key" || cfg.Listen != "127.0.0.1:1081" {
		t.Fatalf("unexpected config: %+v", cfg)
	}

	cfg, err = resolveConfig(options{
		configPath: path,
		server:     "127.0.0.1:9002",
		key:        "flag-key",
		listen:     "127.0.0.1:1082",
	}, "env-key")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "127.0.0.1:9002" || cfg.Key != "flag-key" || cfg.Listen != "127.0.0.1:1082" {
		t.Fatalf("flags did not override config: %+v", cfg)
	}

	cfg, err = resolveConfig(options{}, "env-key")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "127.0.0.1:9001" || cfg.Key != "env-key" || cfg.Listen != "127.0.0.1:1080" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}

	if _, err := resolveConfig(options{}, ""); err == nil || !strings.Contains(err.Error(), "missing vn-v1 user key") {
		t.Fatalf("expected missing key error, got %v", err)
	}
	if _, err := resolveConfig(options{listen: "0.0.0.0:1080"}, "env-key"); err == nil {
		t.Fatal("expected non-loopback listen error")
	}
}
