package p2p

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/hhy50/vnray/internal/tcp"
)

func newTestSessions(t *testing.T) (*quicSession, *quicSession) {
	t.Helper()
	links, ids := testLinks(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var sessions [2]*quicSession
	token := make([]byte, 32)
	rand.Read(token)
	results := make(chan error, 2)
	for i := range 2 {
		remote := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: links[1-i].packets.LocalAddr().(*net.UDPAddr).Port}
		go func() {
			var err error
			sessions[i], err = links[i].open(ctx, ids[1-i], remote, token, i == 1, nil)
			results <- err
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			cancel()
			t.Error(err)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	return sessions[0], sessions[1]
}

func TestNativeStreamIsolation(t *testing.T) {
	client, server := newTestSessions(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	_ = server.SetDeadline(deadline)
	slow, err := client.OpenStreamContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.ReleaseStream(slow)
	if _, err := slow.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	blocked, err := server.AcceptStream()
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.ReleaseStream(blocked)

	// 不读取第一条流，填满它的接收窗口。
	_ = slow.SetWriteDeadline(time.Now().Add(150 * time.Millisecond))
	if _, err := slow.Write(make([]byte, 12<<20)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("expected stream flow control timeout, got %v", err)
	}
	fast, err := client.OpenStreamContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.ReleaseStream(fast)
	_ = fast.SetDeadline(deadline)
	if fast.ID() == slow.ID() {
		t.Fatal("streams share an ID")
	}
	if _, err := fast.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	if err := fast.Close(); err != nil {
		t.Fatal(err)
	}
	remote, err := server.AcceptStream()
	if err != nil {
		t.Fatal(err)
	}
	_ = remote.SetDeadline(deadline)
	if data, err := io.ReadAll(remote); err != nil || string(data) != "ping" {
		t.Fatalf("request %q: %v", data, err)
	}
	if _, err := remote.Write([]byte("pong")); err != nil {
		t.Fatal(err)
	}
	if err := remote.Close(); err != nil {
		t.Fatal(err)
	}
	if data, err := io.ReadAll(fast); err != nil || string(data) != "pong" {
		t.Fatalf("response %q: %v", data, err)
	}
}

func TestNativeStreamCredit(t *testing.T) {
	client, server := newTestSessions(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	_ = server.SetDeadline(deadline)
	// 超过 libp2p 配置的 256 条入站流上限。
	for i := range 300 {
		a, err := tcp.OpenStreamContext(ctx, client)
		if err != nil {
			t.Fatalf("stream %d: %v", i, err)
		}
		if err := a.Close(); err != nil {
			t.Fatal(err)
		}
		b, err := server.AcceptStream()
		if err != nil {
			t.Fatal(err)
		}
		_ = a.SetReadDeadline(deadline)
		_ = b.SetReadDeadline(deadline)
		if _, err := io.Copy(io.Discard, b); err != nil {
			t.Fatal(err)
		}
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, a); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNativeSessionCancel(t *testing.T) {
	client, server := newTestSessions(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := tcp.OpenStreamContext(ctx, client); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled open: %v", err)
	}
	_ = server.SetDeadline(time.Now().Add(-time.Second))
	if _, err := server.AcceptStream(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("accept deadline: %v", err)
	}
	_ = server.SetDeadline(time.Time{})
	done := make(chan error, 1)
	go func() { _, err := server.AcceptStream(); done <- err }()
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("accept after disconnect")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("accept blocked after disconnect")
	}
	select {
	case <-server.CloseChan():
	case <-time.After(time.Second):
		t.Fatal("missing connection close signal")
	}
	if !client.IsClosed() || !server.IsClosed() {
		t.Fatal("connection not closed")
	}
}

func TestNativeRejectLegacyHandshake(t *testing.T) {
	client, server := newTestSessions(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	stream, err := client.OpenStreamContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.ReleaseStream(stream)
	if _, err := stream.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := server.confirm(ctx, true); err == nil || ctx.Err() != nil {
		t.Fatalf("expected immediate rejection of legacy yamux handshake, got %v", err)
	}
}
