// Package user 提供基于 P2P 直连的用户侧会话服务。
package user

import (
	"context"
	"errors"
	"net"
	"runtime"
	"time"

	"github.com/hhy50/vnray/internal/logging"
	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/transport"
	"github.com/hhy50/vnray/internal/userclient"
)

const retryInterval = 5 * time.Second

// RunSOCKS serves SOCKS5 CONNECT on listen while a direct session is available.
func RunSOCKS(ctx context.Context, server, key, listen string) error {
	req := protocol.UserAuthRequest{
		Key:  key,
		Info: protocol.UserInfo{Name: "vnuser", OS: runtime.GOOS, Arch: runtime.GOARCH},
	}
	return runSessions(ctx, server, req, listen)
}

func runSessions(ctx context.Context, server string, req protocol.UserAuthRequest, listen string) error {
	for ctx.Err() == nil {
		peer, err := userclient.DialDirect(ctx, server, req)
		if err == nil {
			serveErr := listenAndServe(ctx, listen, peer)
			_ = peer.Close()
			if serveErr != nil && ctx.Err() == nil {
				return serveErr
			}
			err = errors.New("P2P session closed")
		}
		if ctx.Err() != nil {
			return nil
		}
		logging.Warn("user: retrying direct connection", "err", err, "after", retryInterval)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(retryInterval):
		}
	}
	return nil
}

// Relay copies both directions and handles TCP half-close.
func Relay(ctx context.Context, local, remote net.Conn) {
	transport.ProxyBidirectional(local, remote, "user.p2p", transport.ProxyOptions{Context: ctx})
}
