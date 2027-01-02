package dcutr

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
)

func TestNativeStreams(t *testing.T) {
	for _, addr := range []string{"/ip4/127.0.0.1/udp/0/quic-v1", "/ip4/127.0.0.1/tcp/0"} {
		t.Run(addr, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			a, err := libp2p.New(libp2p.ListenAddrStrings(addr), libp2p.DisableRelay())
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			b, err := libp2p.New(libp2p.NoListenAddrs, libp2p.DisableRelay())
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			accepted := make(chan *nativeSession, 1)
			a.SetStreamHandler(sessionProtocol, func(stream network.Stream) {
				s, err := newSession(ctx, a, stream, true)
				if err != nil {
					t.Error(err)
				}
				accepted <- s
			})
			if err := b.Connect(ctx, peer.AddrInfo{ID: a.ID(), Addrs: a.Addrs()}); err != nil {
				t.Fatal(err)
			}
			anchor, err := b.NewStream(ctx, a.ID(), sessionProtocol)
			if err != nil {
				t.Fatal(err)
			}
			user, err := newSession(ctx, b, anchor, false)
			if err != nil {
				t.Fatal(err)
			}
			defer user.Close()
			agent := <-accepted
			if agent == nil {
				t.Fatal("no session")
			}
			defer agent.Close()
			agent.SetDeadline(time.Now().Add(time.Millisecond))
			if _, err := agent.AcceptStream(); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("deadline: %v", err)
			}
			agent.SetDeadline(time.Now().Add(5 * time.Second))
			first, err := user.OpenStreamContext(ctx)
			if err != nil {
				t.Fatal(err)
			}
			bulk, err := agent.AcceptStream()
			if err != nil {
				t.Fatal(err)
			}
			if first.(*nativeStream).Protocol() != forwardProtocol || bulk.(*nativeStream).Protocol() != forwardProtocol {
				t.Fatal("unexpected protocol")
			}
			blocked := make(chan error, 1)
			go func() {
				chunk := make([]byte, 64<<10)
				for {
					if _, err := bulk.Write(chunk); err != nil {
						blocked <- err
						return
					}
				}
			}()
			if _, err := io.ReadFull(first, make([]byte, 1024)); err != nil {
				t.Fatal(err)
			}
			time.Sleep(100 * time.Millisecond)
			next, err := user.OpenStreamContext(ctx)
			if err != nil {
				t.Fatal(err)
			}
			interactive, err := agent.AcceptStream()
			if err != nil {
				t.Fatal(err)
			}
			if first.(*nativeStream).Stream.ID() == next.(*nativeStream).Stream.ID() {
				t.Fatal("forwarding shared a libp2p stream")
			}
			for _, s := range []network.Stream{interactive.(*nativeStream).Stream, next.(*nativeStream).Stream} {
				if err := s.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := next.Write([]byte("ping")); err != nil {
				t.Fatal(err)
			}
			if err := next.Close(); err != nil {
				t.Fatal(err)
			}
			if data, err := io.ReadAll(interactive); err != nil || !bytes.Equal(data, []byte("ping")) {
				t.Fatalf("request: %q %v", data, err)
			}
			if _, err := interactive.Write([]byte("pong")); err != nil {
				t.Fatal(err)
			}
			if err := interactive.Close(); err != nil {
				t.Fatal(err)
			}
			if data, err := io.ReadAll(next); err != nil || !bytes.Equal(data, []byte("pong")) {
				t.Fatalf("reply: %q %v", data, err)
			}
			select {
			case err := <-blocked:
				t.Fatalf("bulk stream failed early: %v", err)
			default:
			}
			done := make(chan struct{})
			go func() { agent.Close(); close(done) }()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("session close blocked")
			}
			select {
			case <-blocked:
			case <-time.After(2 * time.Second):
				t.Fatal("write survived session close")
			}
			if _, err := agent.AcceptStream(); err == nil {
				t.Fatal("accepted after close")
			}
		})
	}
}
