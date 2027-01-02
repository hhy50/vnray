package dcutr

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/relay"
	quic "github.com/libp2p/go-libp2p/p2p/transport/quic"
	lptcp "github.com/libp2p/go-libp2p/p2p/transport/tcp"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"

	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/rule"
	"github.com/hhy50/vnray/internal/tcp"
)

const registrationProtocol = "/vnray/registration/1.0.0"
const sessionProtocol = "/vnray/session/2.0.0"
const forwardProtocol = "/vnray/forward/1.0.0"

// Relay 只接受已认证控制流配对的一次性节点。
type Relay struct {
	h             host.Host
	service       *relay.Relay
	port, tcpPort uint16
	pending       sync.Map
	acl           access
}
type access struct {
	mu    sync.Mutex
	pairs map[peer.ID]peer.ID
}

// AllowReserve 仅设备端可以预留中转。
func (a *access) AllowReserve(id peer.ID, _ ma.Multiaddr) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.pairs[id]
	return ok
}

// AllowConnect 校验控制通道给出的源和目标。
func (a *access) AllowConnect(src peer.ID, _ ma.Multiaddr, dst peer.ID) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return src != "" && a.pairs[dst] == src
}

func (a *access) pair(src, dst peer.ID) (func(), error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if src == dst || src == "" || dst == "" || a.pairs[dst] != "" {
		return nil, errors.New("invalid relay pair")
	}
	a.pairs[dst] = src
	return func() { a.mu.Lock(); delete(a.pairs, dst); a.mu.Unlock() }, nil
}

func options(quicTransport libp2p.Option) []libp2p.Option {
	return []libp2p.Option{libp2p.NoTransports, quicTransport, libp2p.Transport(lptcp.NewTCPTransport), libp2p.DisableMetrics()}
}

// Listen 启动 QUIC 协调服务及可选的 TCP 监听。
func Listen(addr string, tcpPort uint16) (*Relay, error) {
	a, err := net.ResolveUDPAddr("udp4", addr)
	if err != nil {
		return nil, err
	}
	if len(a.IP) == 0 {
		a.IP = net.IPv4zero
	}
	bind := fmt.Sprintf("/ip4/%s", a.IP)
	addrs := []string{fmt.Sprintf("%s/udp/%d/quic-v1", bind, a.Port)}
	if tcpPort != 0 {
		addrs = append(addrs, fmt.Sprintf("%s/tcp/%d", bind, tcpPort))
	}
	h, err := libp2p.New(append(options(libp2p.Transport(quic.NewTransport)), libp2p.ListenAddrStrings(addrs...), libp2p.DisableRelay())...)
	if err != nil {
		return nil, err
	}
	// 端口为 0 时必须公布实际绑定的端口，并确认所有指定的监听都已启动。
	var udp uint16
	tcpReady := tcpPort == 0
	for _, bound := range h.Network().ListenAddresses() {
		if value, err := bound.ValueForProtocol(ma.P_UDP); err == nil {
			n, err := strconv.ParseUint(value, 10, 16)
			if err == nil {
				udp = uint16(n)
			}
		}
		if value, err := bound.ValueForProtocol(ma.P_TCP); err == nil && value == strconv.Itoa(int(tcpPort)) {
			tcpReady = true
		}
	}
	if udp == 0 || !tcpReady {
		_ = h.Close()
		return nil, errors.New("DCUtR relay failed to bind all configured ports")
	}
	r := &Relay{h: h, port: udp, tcpPort: tcpPort, acl: access{pairs: make(map[peer.ID]peer.ID)}}
	rc := relay.DefaultResources()
	// 中转只承载打洞协商，保留 libp2p 默认流量上限。
	rc.Limit.Duration = Timeout
	rc.MaxCircuits = 1
	rc.MaxReservationsPerIP = rc.MaxReservations
	r.service, err = relay.New(h, relay.WithACL(&r.acl), relay.WithResources(rc))
	if err != nil {
		h.Close()
		return nil, err
	}
	h.SetStreamHandler(registrationProtocol, r.register)
	return r, nil
}

// Close 关闭中转监听以及所有中转连接。
func (r *Relay) Close() error { return errors.Join(r.service.Close(), r.h.Close()) }

type registration struct {
	id   peer.ID
	addr ma.Multiaddr
}

func (r *Relay) register(s network.Stream) {
	defer s.Close()
	_ = s.SetDeadline(time.Now().Add(4 * time.Second))
	var token [32]byte
	if _, err := io.ReadFull(s, token[:]); err != nil {
		return
	}
	ch, ok := r.pending.LoadAndDelete(token)
	if !ok {
		return
	}
	ch.(chan registration) <- registration{s.Conn().RemotePeer(), s.Conn().RemoteMultiaddr()}
}

// Exchange 通过加密控制流绑定临时 Peer ID，等待设备完成 Circuit Relay v2 预留。
func (r *Relay) Exchange(ctx context.Context, user, device tcp.Stream, policy rule.Rule) (func(), error) {
	streams := [2]tcp.Stream{user, device}
	var regs [2]registration
	var wait [2]chan registration
	for i, s := range streams {
		var token [32]byte
		rand.Read(token[:])
		wait[i] = make(chan registration, 1)
		r.pending.Store(token, wait[i])
		defer r.pending.Delete(token)
		offer := protocol.PunchMessage{RelayID: r.h.ID().String(), Port: r.port, RelayTCP: r.tcpPort, Token: token[:]}
		if i == 1 {
			offer.Reject, offer.Direct = policy.Reject, policy.Direct
		}
		if err := protocol.WritePunch(s, protocol.Punch, offer); err != nil {
			return nil, err
		}
	}
	for i, ch := range wait {
		select {
		case regs[i] = <-ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	revoke, err := r.acl.pair(regs[0].id, regs[1].id)
	if err != nil {
		return nil, err
	}
	ip0, _ := manet.ToIP(regs[0].addr)
	ip1, _ := manet.ToIP(regs[1].addr)
	for _, i := range []int{1, 0} {
		msg := protocol.PunchMessage{PeerID: regs[1-i].id.String(), Peer: regs[i].addr.String(), SameNetwork: ip0.Equal(ip1)}
		if err = protocol.WritePunch(streams[i], protocol.PunchResult, msg); err != nil {
			revoke()
			return nil, err
		}
		if i == 1 {
			if _, err = protocol.ReadPunch(device, protocol.PunchResult); err != nil {
				revoke()
				return nil, err
			}
		}
	}
	return revoke, nil
}
