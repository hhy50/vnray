package dcutr

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	circuit "github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/client"
	"github.com/libp2p/go-libp2p/p2p/protocol/holepunch"
	quic "github.com/libp2p/go-libp2p/p2p/transport/quic"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/rule"
	"github.com/hhy50/vnray/internal/tcp"
)

type signalConn struct{ net.Conn }

type pathConn struct {
	network.Conn
	id            peer.ID
	local, remote ma.Multiaddr
	limited       bool
}

func (c pathConn) RemotePeer() peer.ID           { return c.id }
func (c pathConn) LocalMultiaddr() ma.Multiaddr  { return c.local }
func (c pathConn) RemoteMultiaddr() ma.Multiaddr { return c.remote }
func (c pathConn) Stat() network.ConnStats {
	var s network.ConnStats
	s.Limited = c.limited
	return s
}

func TestDirectConnection(t *testing.T) {
	direct := ma.StringCast("/ip4/127.0.0.1/udp/1234/quic-v1")
	circuit := ma.StringCast("/ip4/127.0.0.1/tcp/5678/p2p-circuit")
	for _, tc := range []struct {
		name string
		conn pathConn
		want bool
	}{
		{"direct", pathConn{id: "peer", local: direct, remote: direct}, true},
		{"wrong peer", pathConn{id: "other", local: direct, remote: direct}, false},
		{"limited", pathConn{id: "peer", local: direct, remote: direct, limited: true}, false},
		{"local circuit", pathConn{id: "peer", local: circuit, remote: direct}, false},
		{"remote circuit", pathConn{id: "peer", local: direct, remote: circuit}, false},
	} {
		if directConnection(tc.conn, "peer") != tc.want {
			t.Errorf("%s: expected direct=%v", tc.name, tc.want)
		}
	}
}

func (signalConn) ID() uint32           { return 1 }
func (signalConn) RemoteAddr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1234} }

type blocked struct {
	rounds  atomic.Int32
	recover bool
}

func (b *blocked) FilterLocal(_ peer.ID, a []ma.Multiaddr) []ma.Multiaddr {
	if b.rounds.Add(1) > 1 && b.recover {
		return a
	}
	return []ma.Multiaddr{ma.StringCast("/ip4/127.0.0.1/udp/1/quic-v1")}
}
func (*blocked) FilterRemote(_ peer.ID, a []ma.Multiaddr) []ma.Multiaddr { return a }

type attempts struct{ atomic.Int32 }

func (a *attempts) Trace(e *holepunch.Event) {
	if e.Type == holepunch.HolePunchAttemptEvtT {
		a.Add(1)
	}
}

func TestPrivateRelay(t *testing.T) {
	acl := access{pairs: map[peer.ID]peer.ID{}}
	if acl.AllowReserve("a", nil) || acl.AllowConnect("a", nil, "b") {
		t.Fatal("public relay")
	}
	revoke, err := acl.pair("a", "b")
	if err != nil {
		t.Fatal(err)
	}
	if !acl.AllowReserve("b", nil) || acl.AllowReserve("a", nil) || !acl.AllowConnect("a", nil, "b") || acl.AllowConnect("other", nil, "b") {
		t.Fatal("bad pair")
	}
	revoke()
	if acl.AllowReserve("b", nil) || acl.AllowConnect("a", nil, "b") {
		t.Fatal("revocation failed")
	}
}

func TestOfficialDCUtR(t *testing.T) {
	t.Run("direct", func(t *testing.T) { testPath(t, false, false, false) })
	t.Run("retry-direct", func(t *testing.T) { testPath(t, false, false, true) })
	t.Run("blocked", func(t *testing.T) { testPath(t, true, false, false) })
	t.Run("tcp-coordination-blocked", func(t *testing.T) { testPath(t, true, true, false) })
}

func testPath(t *testing.T, block, tcpOnly, retry bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 14*time.Second)
	defer cancel()
	addr := "127.0.0.1:0"
	policy := rule.Rule{Reject: []string{"blocked.example"}, Direct: []string{"direct.example"}}
	var tcpPort uint16
	if tcpOnly {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		tcpPort = uint16(listener.Addr().(*net.TCPAddr).Port)
		listener.Close()
	}
	r, err := Listen(addr, tcpPort)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if !block {
		outsider, err := libp2p.New(append(options(libp2p.Transport(quic.NewTransport)), libp2p.NoListenAddrs)...)
		if err != nil {
			t.Fatal(err)
		}
		defer outsider.Close()
		relay := peer.AddrInfo{ID: r.h.ID(), Addrs: r.h.Addrs()}
		if err := outsider.Connect(ctx, relay); err != nil {
			t.Fatal(err)
		}
		if _, err := circuit.Reserve(ctx, outsider, relay); err == nil {
			t.Fatal("unpaired peer reserved circuit")
		}
	}
	var signals [2]signalConn
	var results [2]chan tcp.Session
	var count attempts
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	for i := range signals {
		a, b := net.Pipe()
		defer a.Close()
		defer b.Close()
		signals[i] = signalConn{a}
		results[i] = make(chan tcp.Session, 1)
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer close(results[i])
			offer, e := protocol.ReadPunch(b, protocol.Punch)
			if e != nil {
				t.Error(e)
				return
			}
			if offer.RelayID == "" || offer.Port == 0 {
				t.Error("missing relay information")
			}
			if i == 0 && (len(offer.Reject) != 0 || len(offer.Direct) != 0) {
				t.Error("policy exposed to user")
			}
			if i == 1 && (!slices.Equal(offer.Reject, policy.Reject) || !slices.Equal(offer.Direct, policy.Direct)) {
				t.Error("missing egress rules")
			}
			if tcpOnly {
				offer.Port = 1
			}
			opts := []holepunch.Option{holepunch.WithTracer(&count)}
			if block || retry {
				opts = append(opts, holepunch.WithAddrFilter(&blocked{recover: retry}))
			}
			s, e := connect(ctx, signalConn{b}, offer, i == 1, opts...)
			if block {
				if s != nil || i == 0 && !errors.Is(e, ErrNoDirectPath) {
					t.Errorf("side %d: unexpected direct-only result %v", i, e)
				}
				if i == 0 {
					cancel()
				}
			} else if e != nil {
				t.Error(e)
			}
			results[i] <- s
		}()
	}
	revoke, err := r.Exchange(ctx, signals[0], signals[1], policy)
	if err != nil {
		t.Fatal(err)
	}
	defer revoke()
	if block {
		for _, ch := range results {
			if s := <-ch; s != nil {
				s.Close()
				t.Fatal("unexpected relay session")
			}
		}
		if count.Load() == 0 {
			t.Fatal("no DCUtR attempts")
		}
		return
	}
	var sessions [2]tcp.Session
	for i, ch := range results {
		select {
		case s := <-ch:
			if s == nil {
				t.Fatal("session failed")
			}
			sessions[i] = s
			defer s.Close()
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if retry && count.Load() < 4 {
		t.Fatal("missing second DCUtR round")
	}
	if count.Load() == 0 {
		t.Fatal("official DCUtR was not invoked")
	}
	relayed := sessions[0].RemoteAddr().Network() == "p2p-circuit"
	if relayed || sessions[1].RemoteAddr().Network() == "p2p-circuit" {
		t.Fatalf("relayed=%v attempts=%d", relayed, count.Load())
	}
	t.Logf("relayed=%v DCUtR attempts=%d", relayed, count.Load())
	data := bytes.Repeat([]byte("vnray"), 256<<10)
	sent := make(chan error, 1)
	go func() {
		stream, e := sessions[0].OpenStream()
		if e == nil {
			defer stream.Close()
			_, e = stream.Write(data)
		}
		sent <- e
	}()
	sessions[1].SetDeadline(time.Now().Add(4 * time.Second))
	in, err := sessions[1].AcceptStream()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	in.SetDeadline(time.Now().Add(5 * time.Second))
	got := make([]byte, len(data))
	if _, err = io.ReadFull(in, got); err != nil || !bytes.Equal(data, got) {
		t.Fatal("data corrupted", err)
	}
	if err = <-sent; err != nil {
		t.Fatal(err)
	}
	signals[1].Close()
	select {
	case <-sessions[0].CloseChan():
	case <-time.After(3 * time.Second):
		t.Fatal("channel survived revocation")
	}
}

func TestRejectMissingRelay(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	offer := protocol.PunchMessage{Port: 9000, Token: make([]byte, 32)}
	if _, err := Accept(t.Context(), signalConn{a}, offer); err == nil {
		t.Fatal("missing relay ID accepted")
	}
}
