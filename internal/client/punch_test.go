package client

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/hhy50/vnray/internal/acl"
	"github.com/hhy50/vnray/internal/dispatch"
	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/rule"
)

func TestPeerOnlyAcceptsForward(t *testing.T) {
	addr := protocol.Address{Host: "127.0.0.1", Port: 1234}
	good, err := protocol.NewForwardFrame(addr)
	if err != nil {
		t.Fatal(err)
	}
	var wire bytes.Buffer
	if err := protocol.NewEncoder(&wire).WriteFrame(good); err != nil {
		t.Fatal(err)
	}
	badCRC := wire.Bytes()
	badCRC[len(badCRC)-1] ^= 1
	for _, tc := range []struct {
		name  string
		typ   protocol.Type
		flags byte
	}{
		{"portmap", protocol.PortMap, 0},
		{"tunnel", protocol.Tunnel, 0},
		{"config", protocol.ConfigPush, 0},
		{"udp", protocol.Forward, protocol.FlagUDP},
		{"crc", protocol.Forward, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, in := newTestRelayStreams(t)
			done := make(chan struct{})
			go func() { defer close(done); new(Client).peerForward(context.Background(), in, nil) }()
			if tc.name == "crc" {
				_, err = out.Write(badCRC)
			} else {
				frame, _ := protocol.NewForwardFrame(addr)
				frame.Type, frame.Flags = tc.typ, tc.flags
				err = protocol.NewEncoder(out).WriteFrame(frame)
			}
			if err != nil {
				t.Fatal(err)
			}
			_ = out.Close()
			data, err := io.ReadAll(out)
			if err != nil || len(data) != 0 {
				t.Fatalf("unexpected reply: %x %v", data, err)
			}
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("peer handler did not exit")
			}
		})
	}
}

func TestPeerDirectStillUsesACL(t *testing.T) {
	guard, err := acl.NewGuard("", "127.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	policy, err := rule.Compile("office", rule.Rule{Direct: []string{"*"}})
	if err != nil {
		t.Fatal(err)
	}
	c := Client{direct: guard.Wrap(dispatch.NewDefaultDispatcher(nil, "direct", dispatch.NewDirectOutbound("direct")))}
	out, in := newTestRelayStreams(t)
	go c.peerForward(context.Background(), in, policy)
	frame, err := protocol.NewForwardFrame(protocol.Address{Host: "127.0.0.1", Port: 80})
	if err != nil {
		t.Fatal(err)
	}
	if err := protocol.NewEncoder(out).WriteFrame(frame); err != nil {
		t.Fatal(err)
	}
	reply, err := protocol.NewDecoder(out).ReadFrame()
	if err != nil {
		t.Fatal(err)
	}
	body, err := protocol.ReadPayload(reply)
	if err != nil || reply.Type != protocol.ForwardResult || !bytes.Contains(body, []byte("acl:")) {
		t.Fatalf("missing ACL rejection: %q %v", body, err)
	}
}
