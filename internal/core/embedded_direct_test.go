package core

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/tcp"
	"github.com/hhy50/vnray/internal/userclient"
	"github.com/hhy50/vnray/user"
)

type grantPunchStream struct{ net.Conn }

func (grantPunchStream) ID() uint32 { return 1 }

func TestEmbeddedControlRejectsForward(t *testing.T) {
	local, remote := net.Pipe()
	defer local.Close()
	defer remote.Close()
	_ = local.SetDeadline(time.Now().Add(3 * time.Second))
	done := make(chan error, 1)
	go func() { done <- new(EmbeddedServer).userStream(&tcp.SessionInfo{}, grantPunchStream{remote}) }()
	request, err := protocol.NewForwardFrame(protocol.Address{Host: "127.0.0.1", Port: 5555})
	if err != nil {
		t.Fatal(err)
	}
	if err = protocol.NewEncoder(local).WriteFrame(request); err != nil {
		t.Fatal(err)
	}
	frame, err := protocol.NewDecoder(local).ReadFrame()
	if err != nil || frame.Type != protocol.ForwardResult {
		t.Fatal("missing refusal", err)
	}
	payload, err := protocol.ReadPayload(frame)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := protocol.ParseReply(payload)
	if err != nil || reply.OK || reply.Reason != "P2P required" {
		t.Fatal("unexpected forwarding result", reply, err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
}

func TestUnavailableRelayRefusesSession(t *testing.T) {
	s, device := newTestGrantServer(t)
	if err := s.relay.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if peer, err := userclient.DialDirect(ctx, s.UserAddr(), protocol.UserAuthRequest{Key: device.UserKey()}); err == nil {
		peer.Close()
		t.Fatal("unavailable relay accepted")
	}
	if device.IsClosed() {
		t.Fatal("device disconnected")
	}
}

func TestEmbeddedServiceCancellation(t *testing.T) {
	s, device := newTestGrantServer(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var service user.Service
	ready := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.Run(ctx, s.UserAddr(), device.UserKey(), func(err error) {
			select {
			case ready <- err:
			case <-ctx.Done():
			}
		})
	}()
	select {
	case err := <-ready:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("service did not stop")
	}
	if device.IsClosed() {
		t.Fatal("user cancellation disconnected the device")
	}
}
