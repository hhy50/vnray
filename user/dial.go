package user

import (
	"context"
	"net"
	"net/netip"

	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/userclient"
)

// DialTCP opens a dedicated P2P stream. Closing it releases the control session too.
func DialTCP(ctx context.Context, server, key string, dst netip.AddrPort) (net.Conn, error) {
	if !dst.IsValid() || dst.Port() == 0 {
		return nil, net.InvalidAddrError("invalid destination")
	}
	req := protocol.UserAuthRequest{Key: key, Info: protocol.UserInfo{Name: "amos-server"}}
	peer, err := userclient.DialDirect(ctx, server, req)
	if err != nil {
		return nil, err
	}
	conn, err := peer.ForwardContext(ctx, protocol.Address{Host: dst.Addr().String(), Port: dst.Port()})
	if err != nil {
		_ = peer.Close()
		return nil, err
	}
	return &directConn{Conn: conn, peer: peer}, nil
}

type directConn struct {
	net.Conn
	peer *userclient.Client
}

func (c *directConn) Close() error {
	defer c.peer.Close()
	return c.Conn.Close()
}
