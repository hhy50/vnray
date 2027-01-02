package dcutr

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	rcmgr "github.com/libp2p/go-libp2p/p2p/host/resource-manager"
	circuit "github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/client"
	"github.com/libp2p/go-libp2p/p2p/protocol/holepunch"
	"github.com/libp2p/go-libp2p/p2p/protocol/identify"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"

	"github.com/hhy50/vnray/internal/logging"
	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/routine"
	"github.com/hhy50/vnray/internal/tcp"
)

type trace struct{}

// Trace 记录官方 DCUtR 的握手结果，不记录控制凭据。
func (trace) Trace(e *holepunch.Event) {
	if start, ok := e.Evt.(*holepunch.StartHolePunchEvt); ok {
		logging.Info("dcutr: starting attempt", "remote_candidates", len(start.RemoteAddrs), "rtt", start.RTT)
	}
	if e.Type == holepunch.EndHolePunchEvtT || e.Type == holepunch.ProtocolErrorEvtT {
		if result, ok := e.Evt.(*holepunch.EndHolePunchEvt); ok {
			logging.Info("dcutr: attempt ended", "success", result.Success, "elapsed", result.EllapsedTime)
		} else {
			logging.Warn("dcutr: coordination failed", "event", e.Type)
		}
	}
}

func relayInfo(signal tcp.Stream, offer protocol.PunchMessage) (peer.AddrInfo, error) {
	id, err := peer.Decode(offer.RelayID)
	addr, e := netip.ParseAddrPort(signal.RemoteAddr().String())
	if err != nil || e != nil || !addr.Addr().Unmap().Is4() || offer.Port == 0 || len(offer.Token) != 32 {
		return peer.AddrInfo{}, errors.New("invalid DCUtR relay")
	}
	base := "/ip4/" + addr.Addr().Unmap().String()
	addrs := []ma.Multiaddr{ma.StringCast(fmt.Sprintf("%s/udp/%d/quic-v1", base, offer.Port))}
	if offer.RelayTCP != 0 {
		addrs = append(addrs, ma.StringCast(fmt.Sprintf("%s/tcp/%d", base, offer.RelayTCP)))
	}
	return peer.AddrInfo{ID: id, Addrs: addrs}, nil
}

func register(ctx context.Context, h host.Host, relay peer.AddrInfo, signal tcp.Stream, token []byte) (protocol.PunchMessage, error) {
	if err := h.Connect(ctx, relay); err != nil {
		return protocol.PunchMessage{}, fmt.Errorf("connect relay: %w", err)
	}
	s, err := h.NewStream(ctx, relay.ID, registrationProtocol)
	if err != nil {
		return protocol.PunchMessage{}, err
	}
	defer s.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = s.SetDeadline(deadline)
	}
	if _, err = s.Write(token); err != nil {
		return protocol.PunchMessage{}, err
	}
	return protocol.ReadPunch(signal, protocol.PunchResult)
}

func (d *discovery) addresses(h host.Host, observed ma.Multiaddr, local bool) []ma.Multiaddr {
	d.mu.Lock()
	result := append([]ma.Multiaddr{observed}, d.mapped...)
	d.mu.Unlock()
	listeners, _ := h.Network().InterfaceListenAddresses()
	for _, a := range listeners {
		if manet.IsPublicAddr(a) || local && manet.IsPrivateAddr(a) {
			result = append(result, a)
		}
	}
	return ma.Unique(result)
}

// Timeout 限制配对、DCUtR 协商和数据流建立的总耗时。
const Timeout = 10 * time.Second

// ErrNoDirectPath 表示打洞结束后没有直连可用。
var ErrNoDirectPath = errors.New("dcutr: direct connection unavailable, relay fallback disabled")

// Dial 在已认证的用户控制流上申请直连。
func Dial(ctx context.Context, signal tcp.Stream) (tcp.Session, error) {
	if err := protocol.NewEncoder(signal).WriteFrame(protocol.NewBufferedFrame(protocol.Punch, nil)); err != nil {
		return nil, err
	}
	offer, err := protocol.ReadPunch(signal, protocol.Punch)
	if err != nil {
		return nil, err
	}
	return connect(ctx, signal, offer, false, holepunch.WithTracer(trace{}))
}

// Accept 在客户端接受服务端授权的直连。
func Accept(ctx context.Context, signal tcp.Stream, offer protocol.PunchMessage) (tcp.Session, error) {
	return connect(ctx, signal, offer, true, holepunch.WithTracer(trace{}))
}

func connect(ctx context.Context, signal tcp.Stream, offer protocol.PunchMessage, accept bool, opts ...holepunch.Option) (tcp.Session, error) {
	relay, err := relayInfo(signal, offer)
	if err != nil {
		return nil, err
	}
	gate := &pairGate{relay: relay.ID}
	var d discovery
	// 协商电路与双栈候选同时占用连接额度，只放宽这次配对独占的 Host。
	limits := rcmgr.DefaultLimits
	libp2p.SetDefaultServiceLimits(&limits)
	limits.PeerBaseLimit.Conns = 16
	limits.PeerBaseLimit.ConnsOutbound = 16
	manager, err := rcmgr.NewResourceManager(rcmgr.NewFixedLimiter(limits.AutoScale()))
	if err != nil {
		return nil, err
	}
	h, err := libp2p.New(append(options(libp2p.Transport(d.transport)), libp2p.ResourceManager(manager), libp2p.ConnectionGater(gate), libp2p.EnableRelay(), libp2p.ListenAddrStrings(
		"/ip4/0.0.0.0/udp/0/quic-v1", "/ip4/0.0.0.0/tcp/0", "/ip6/::/udp/0/quic-v1", "/ip6/::/tcp/0"),
		libp2p.AddrsFactory(func([]ma.Multiaddr) []ma.Multiaddr { return nil }))...)
	if err != nil {
		_ = manager.Close()
		return nil, err
	}
	var hp *holepunch.Service
	done := false
	shutdown := func() {
		if hp != nil {
			_ = hp.Close()
		}
		_ = h.Close()
	}
	defer func() {
		if !done {
			shutdown()
		}
	}()
	stop := d.start(ctx, h, stunServers(relay.Addrs[0]))
	defer stop()
	msg, err := register(ctx, h, relay, signal, offer.Token)
	if err != nil {
		return nil, err
	}
	remote, err := peer.Decode(msg.PeerID)
	if err != nil || remote == h.ID() || remote == relay.ID {
		return nil, errors.New("invalid DCUtR peer")
	}
	gate.local.Store(msg.SameNetwork)
	gate.remote.Store(&remote)
	observed, err := ma.NewMultiaddr(msg.Peer)
	if err != nil {
		return nil, err
	}
	candidates := func() []ma.Multiaddr { return d.addresses(h, observed, msg.SameNetwork) }
	ids, ok := h.(interface{ IDService() identify.IDService })
	if !ok {
		return nil, errors.New("libp2p identify unavailable")
	}
	opts = append(opts, holepunch.DirectDialTimeout(1600*time.Millisecond))
	hp, err = holepunch.NewService(h, ids.IDService(), candidates, opts...)
	if err != nil {
		return nil, err
	}
	// 预留完成前必须安装 /libp2p/dcutr，避免错过唯一的入站中转连接。
	for !slices.Contains(h.Mux().Protocols(), holepunch.Protocol) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	stream, err := establish(ctx, h, signal, relay, remote, accept)
	if err != nil {
		return nil, err
	}
	if err = signal.SetDeadline(time.Time{}); err != nil {
		stream.Reset()
		return nil, err
	}
	session, err := newSession(ctx, h, stream, accept)
	if err != nil {
		_ = stream.Reset()
		return nil, err
	}
	done = true
	routine.Go("dcutr.control", func() {
		var end [1]byte
		_, _ = signal.Read(end[:])
		_ = session.Close()
	})
	routine.Go("dcutr.peer", func() {
		var end [1]byte
		_, _ = stream.Read(end[:])
		_ = session.Close()
	})
	routine.Go("dcutr.cleanup", func() {
		<-session.CloseChan()
		_ = signal.SetReadDeadline(time.Now())
		_ = signal.Close()
		shutdown()
	})
	logging.Info("dcutr: session established", "path", session.RemoteAddr().Network(), "stun_mappings", d.count(), "candidates", len(candidates()))
	return session, nil
}

func establish(ctx context.Context, h host.Host, signal tcp.Stream, relay peer.AddrInfo, remote peer.ID, accept bool) (network.Stream, error) {
	if accept {
		incoming := make(chan network.Stream, 1)
		h.SetStreamHandler(sessionProtocol, func(s network.Stream) {
			if !directConnection(s.Conn(), remote) {
				_ = s.Reset()
				return
			}
			select {
			case incoming <- s:
			default:
				_ = s.Reset()
			}
		})
		defer h.RemoveStreamHandler(sessionProtocol)
		if _, err := circuit.Reserve(ctx, h, relay); err != nil {
			return nil, err
		}
		if err := protocol.WritePunch(signal, protocol.PunchResult, protocol.PunchMessage{}); err != nil {
			return nil, err
		}
		select {
		case s := <-incoming:
			return s, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	circuitAddr := ma.StringCast("/p2p/" + relay.ID.String() + "/p2p-circuit")
	if err := h.Connect(ctx, peer.AddrInfo{ID: remote, Addrs: []ma.Multiaddr{circuitAddr}}); err != nil {
		return nil, fmt.Errorf("circuit: %w", err)
	}
	// DCUtR 仅用中转协商。业务协议必须在非受限直连上建立。
	ctx = network.WithNoDial(ctx, "authorized session")
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	s, err := h.NewStream(network.WithDialPeerTimeout(ctx, 6*time.Second), remote, sessionProtocol)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %w", ErrNoDirectPath, err)
	}
	if !directConnection(s.Conn(), remote) {
		_ = s.Reset()
		return nil, ErrNoDirectPath
	}
	return s, nil
}

func directConnection(c network.Conn, remote peer.ID) bool {
	if c.RemotePeer() != remote || c.Stat().Limited {
		return false
	}
	for _, a := range []ma.Multiaddr{c.LocalMultiaddr(), c.RemoteMultiaddr()} {
		if _, err := a.ValueForProtocol(ma.P_CIRCUIT); err == nil {
			return false
		}
	}
	return true
}

type circuitAddr string

func (a circuitAddr) Network() string { return "p2p-circuit" }
func (a circuitAddr) String() string  { return string(a) }

func address(a ma.Multiaddr) net.Addr {
	if _, err := a.ValueForProtocol(ma.P_CIRCUIT); err != nil {
		if _, err := a.ValueForProtocol(ma.P_QUIC_V1); err == nil {
			a, _ = ma.SplitLast(a)
		}
		if addr, err := manet.ToNetAddr(a); err == nil {
			return addr
		}
	}
	return circuitAddr(a.String())
}
