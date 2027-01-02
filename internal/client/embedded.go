package client

import (
	"context"
	"errors"
	"net"

	"github.com/hhy50/vnray/internal/authkey"
	"github.com/hhy50/vnray/internal/config"
	"github.com/hhy50/vnray/internal/dispatch"
	"github.com/hhy50/vnray/internal/protocol"
)

// EmbeddedConfig defines a single embedded client connection.
type EmbeddedConfig struct {
	Server string
	Key    string
	Group  string
	Name   string
	// AllowTCP authorizes each TCP destination before dialing. Nil denies all.
	AllowTCP func(host string, port int) bool
	// WrapTCP optionally adapts a connected, authorized socket before forwarding.
	WrapTCP func(net.Conn) net.Conn
}

// ServeEmbedded uses the existing client runtime until cancellation or disconnect.
// The caller owns retry policy.
func ServeEmbedded(ctx context.Context, cfg EmbeddedConfig) error {
	if err := config.ValidateClientIdentity(cfg.Group, cfg.Name); err != nil {
		return err
	}
	if cfg.Server == "" {
		return errors.New("client server is required")
	}
	if _, err := authkey.Parse(cfg.Key); err != nil {
		return err
	}
	dispatcher := embeddedDispatcher{allow: cfg.AllowTCP, wrap: cfg.WrapTCP}
	c, err := DialContext(ctx, cfg.Server, dispatcher, DialOptions{
		Auth: AuthOptions{Key: cfg.Key},
		Info: protocol.ClientInfo{Group: cfg.Group, Name: cfg.Name},
	})
	if err != nil {
		return err
	}
	defer c.Close()
	return c.ServeContext(ctx)
}

type embeddedDispatcher struct {
	allow func(string, int) bool
	wrap  func(net.Conn) net.Conn
}

func (d embeddedDispatcher) DialTCP(ctx context.Context, dest dispatch.Destination) (net.Conn, error) {
	if (dest.Network != "" && dest.Network != "tcp") || d.allow == nil || !d.allow(dest.Host, dest.Port) {
		return nil, &dispatch.OutboundError{Reason: "TCP destination denied"}
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", dest.String())
	if err != nil || d.wrap == nil {
		return conn, err
	}
	return d.wrap(conn), nil
}

func (embeddedDispatcher) Dispatch(context.Context, dispatch.Destination) (*dispatch.Link, error) {
	return nil, &dispatch.OutboundError{Reason: "embedded client only supports authorized TCP"}
}
