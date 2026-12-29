// Package user 提供基于 P2P 直连的用户侧会话服务。
package user

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/transport"
	"github.com/hhy50/vnray/internal/userclient"
)

// Packets preserves the boundaries of a connected UDP flow.
type Packets = protocol.DatagramConn

// Service shares one direct session across concurrent connections.
type Service struct {
	active atomic.Pointer[userclient.Client]
}

// Run maintains the session until cancellation. Call once per service.
func (s *Service) Run(ctx context.Context, server, key string, report func(error)) {
	req := protocol.UserAuthRequest{Key: key, Info: protocol.UserInfo{Name: "amos-agent", OS: runtime.GOOS, Arch: runtime.GOARCH}}
	for ctx.Err() == nil {
		peer, err := userclient.DialDirect(ctx, server, req)
		if err == nil {
			s.active.Store(peer)
			if report != nil {
				report(nil)
			}
			select {
			case <-ctx.Done():
			case <-peer.Done():
			}
			s.active.Store(nil)
			peer.Close()
			err = errors.New("P2P session closed")
		}
		if ctx.Err() != nil {
			return
		}
		if report != nil {
			report(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (s *Service) target(dst netip.AddrPort) (*userclient.Client, protocol.Address, error) {
	p := s.active.Load()
	if p == nil {
		return nil, protocol.Address{}, errors.New("P2P offline")
	}
	if !dst.IsValid() || dst.Port() == 0 {
		return nil, protocol.Address{}, errors.New("invalid destination")
	}
	return p, protocol.Address{Host: dst.Addr().String(), Port: dst.Port()}, nil
}

// TCP opens one stream to dst.
func (s *Service) TCP(ctx context.Context, dst netip.AddrPort) (net.Conn, error) {
	p, a, e := s.target(dst)
	if e != nil {
		return nil, e
	}
	return p.ForwardContext(ctx, a)
}

// UDP opens one bidirectional datagram flow to dst.
func (s *Service) UDP(ctx context.Context, dst netip.AddrPort) (Packets, error) {
	p, a, e := s.target(dst)
	if e != nil {
		return nil, e
	}
	return p.ForwardUDP(ctx, a)
}

// Relay copies both directions and handles TCP half-close.
func Relay(ctx context.Context, local, remote net.Conn) {
	transport.ProxyBidirectional(local, remote, "user.p2p", transport.ProxyOptions{Context: ctx})
}
