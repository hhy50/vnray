package client

import (
	"bytes"
	"context"
	"io"
	"net"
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
		{"unknown", protocol.Forward, 0x02},
		{"udp_unknown", protocol.Forward, protocol.FlagUDP | 0x02},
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

func TestPeerUDP(t *testing.T) {
	socket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	socket.SetDeadline(time.Now().Add(4 * time.Second))
	c := Client{dispatcher: dispatch.NewDefaultDispatcher(nil, "direct", dispatch.NewDirectOutbound("direct"))}
	out, in := newTestRelayStreams(t)
	defer out.Close()
	go c.peerForward(t.Context(), in, nil)
	frame, err := protocol.NewForwardFrame(protocol.Address{Host: "127.0.0.1", Port: socket.LocalAddr().(*net.UDPAddr).AddrPort().Port()})
	if err != nil {
		t.Fatal(err)
	}
	frame.Flags = protocol.FlagUDP
	if err = protocol.NewEncoder(out).WriteFrame(frame); err != nil {
		t.Fatal(err)
	}
	reply, err := protocol.NewDecoder(out).ReadFrame()
	if err != nil {
		t.Fatal(err)
	}
	payload, err := protocol.ReadPayload(reply)
	if err != nil {
		t.Fatal(err)
	}
	result, err := protocol.ParseReply(payload)
	if err != nil || reply.Type != protocol.ForwardResult || !result.OK {
		t.Fatalf("reply=%+v err=%v", result, err)
	}
	p := protocol.NewDatagramConn(out)
	for _, want := range []string{"first", "second datagram"} {
		if err = p.WritePacket([]byte(want)); err != nil {
			t.Fatal(err)
		}
		var buf [128]byte
		n, src, err := socket.ReadFromUDP(buf[:])
		if err != nil || string(buf[:n]) != want {
			t.Fatalf("received %q err=%v", buf[:n], err)
		}
		if _, err = socket.WriteToUDP(buf[:n], src); err != nil {
			t.Fatal(err)
		}
		got, err := p.ReadPacket()
		if err != nil || string(got) != want {
			t.Fatalf("reply %q err=%v", got, err)
		}
	}
}
