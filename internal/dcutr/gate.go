package dcutr

import (
	"sync/atomic"

	"github.com/libp2p/go-libp2p/core/control"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"
)

type pairGate struct {
	relay  peer.ID
	remote atomic.Pointer[peer.ID]
	local  atomic.Bool
}

// InterceptPeerDial 只接受控制流指定的中转和对端。
func (g *pairGate) InterceptPeerDial(id peer.ID) bool {
	remote := g.remote.Load()
	return id == g.relay || remote != nil && id == *remote
}

// InterceptAddrDial 仅同一出口的节点可尝试内网候选地址。
func (g *pairGate) InterceptAddrDial(id peer.ID, a ma.Multiaddr) bool {
	if !g.InterceptPeerDial(id) {
		return false
	}
	if id == g.relay {
		return true
	}
	if _, err := a.ValueForProtocol(ma.P_CIRCUIT); err == nil {
		relay, err := a.ValueForProtocol(ma.P_P2P)
		return err == nil && relay == g.relay.String()
	}
	return manet.IsPublicAddr(a) || g.local.Load() && (manet.IsPrivateAddr(a) || manet.IsIPLoopback(a))
}

// InterceptAccept 在安全握手后校验身份。
func (*pairGate) InterceptAccept(network.ConnMultiaddrs) bool { return true }

// InterceptSecured 校验认证后的 Peer ID。
func (g *pairGate) InterceptSecured(_ network.Direction, id peer.ID, _ network.ConnMultiaddrs) bool {
	return g.InterceptPeerDial(id)
}

// InterceptUpgraded 拒绝与授权无关的连接。
func (g *pairGate) InterceptUpgraded(c network.Conn) (bool, control.DisconnectReason) {
	return g.InterceptPeerDial(c.RemotePeer()), 0
}
