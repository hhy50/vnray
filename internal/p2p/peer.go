// Package p2p 在同一个 UDP 映射上建立双向认证的 QUIC 会话。
package p2p

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	ic "github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/routine"
	"github.com/hhy50/vnray/internal/tcp"
)

// Timeout 是登记、互探与 QUIC 握手共用的时间上限。
const Timeout = 10 * time.Second

const probeInterval = 100 * time.Millisecond

// Dial 在已认证的用户控制流上申请直连。
func Dial(ctx context.Context, signal tcp.Stream) (tcp.Session, error) {
	if err := protocol.NewEncoder(signal).WriteFrame(protocol.NewBufferedFrame(protocol.Punch, nil)); err != nil {
		return nil, err
	}
	offer, err := protocol.ReadPunch(signal, protocol.Punch)
	if err != nil {
		return nil, err
	}
	return connect(ctx, signal, offer, false)
}

// Accept 在客户端接受服务端授权的直连。
func Accept(ctx context.Context, signal tcp.Stream, offer protocol.PunchMessage) (tcp.Session, error) {
	return connect(ctx, signal, offer, true)
}

func connect(ctx context.Context, signal tcp.Stream, offer protocol.PunchMessage, accept bool) (tcp.Session, error) {
	server, err := netip.ParseAddrPort(signal.RemoteAddr().String())
	if err != nil || !server.Addr().Unmap().Is4() || offer.Port == 0 || len(offer.Token) != sha256.Size {
		return nil, errors.New("p2p: invalid IPv4 rendezvous")
	}
	key, _, err := ic.GenerateEd25519Key(rand.Reader)
	if err != nil {
		return nil, err
	}
	id, err := peer.IDFromPrivateKey(key)
	if err != nil {
		return nil, err
	}
	link := &libLink{}
	ready := false
	defer func() {
		if !ready {
			_ = link.Close()
		}
	}()
	if err = link.listen(key); err != nil {
		return nil, err
	}
	local := lanInterfaces()
	port := link.packets.LocalAddr().(*net.UDPAddr).AddrPort().Port()
	proof := protocol.PunchMessage{PeerID: id.String(), LAN: local.endpoints(port)}
	if err := protocol.WritePunch(signal, protocol.Punch, proof); err != nil {
		return nil, err
	}
	addr := net.UDPAddrFromAddrPort(netip.AddrPortFrom(server.Addr().Unmap(), offer.Port))
	stop := repeat(ctx, func() { _, _ = link.packets.WriteTo(offer.Token, addr) })
	result, err := protocol.ReadPunch(signal, protocol.PunchResult)
	stop()
	if err != nil {
		return nil, err
	}
	endpoint, err := netip.ParseAddrPort(result.Peer)
	if err != nil || !endpoint.Addr().Is4() || endpoint.Port() == 0 || len(result.Token) != sha256.Size {
		return nil, errors.New("p2p: invalid peer")
	}
	remoteID, err := peer.Decode(result.PeerID)
	if err != nil || remoteID == id {
		return nil, errors.New("p2p: invalid remote peer ID")
	}
	if err = signal.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	routine.Go("p2p.peer.control", func() {
		defer close(done)
		var end [1]byte
		_, _ = signal.Read(end[:])
		cancel()
		link.interrupt()
	})
	link.stopControl = func() { _ = signal.SetReadDeadline(time.Now()); <-done }
	session, err := link.open(ctx, remoteID, net.UDPAddrFromAddrPort(endpoint), result.Token, accept, local.match(result.LAN))
	if err != nil {
		return nil, fmt.Errorf("p2p: connect peer: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ready = true
	return session, nil
}

func repeat(ctx context.Context, send func()) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	routine.Go("p2p.peer.probe", func() {
		defer close(done)
		tick := time.NewTicker(probeInterval)
		defer tick.Stop()
		for {
			send()
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	})
	return func() { cancel(); <-done }
}

func probeReply(peer *net.UDPAddr, token []byte, lan []*net.UDPAddr, read func([]byte) (int, net.Addr, error)) *net.UDPAddr {
	var packet [sha256.Size + 2]byte
	for {
		n, addr, err := read(packet[:])
		if err != nil {
			return peer
		}
		// 部分 NAT 面向对端分配不同端口，后续仍需核验 Peer ID。
		if from, ok := addr.(*net.UDPAddr); ok && (from.IP.Equal(peer.IP) || matchesLAN(from, lan)) &&
			n == len(token)+1 && packet[0] == 1 && bytes.Equal(packet[1:n], token) {
			return from
		}
	}
}
