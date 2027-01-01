package core

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/hhy50/vnray/internal/authkey"
	"github.com/hhy50/vnray/internal/config"
	"github.com/hhy50/vnray/internal/dcutr"
	"github.com/hhy50/vnray/internal/tcp"
	"github.com/hhy50/vnray/internal/transport"
)

// EmbeddedConfig configures a data-plane-only server without storage or admin services.
type EmbeddedConfig struct {
	Addr    string
	AuthKey string
	// UserAddr enables a separate encrypted user listener and private DCUtR relay.
	UserAddr string
	// RelayTCP optionally enables a TCP alternative to the QUIC relay.
	RelayTCP uint16
	// OnConnect runs after registration and must return promptly.
	OnConnect func(*EmbeddedSession) error
}

// EmbeddedServer reuses the connector's authentication, session table and heartbeat loop.
type EmbeddedServer struct {
	active     sync.Map
	relay      *dcutr.Relay
	relayTCP   uint16
	connector  *ConnectorService
	userServer *tcp.Server
	users      *embeddedUsers
	sessions   *transport.SessionManager
}

// NewEmbeddedServer constructs a server with encrypted connections and a shared device key.
func NewEmbeddedServer(cfg EmbeddedConfig) (*EmbeddedServer, error) {
	if cfg.Addr == "" {
		return nil, errors.New("server address is required")
	}
	if _, err := authkey.Parse(cfg.AuthKey); err != nil {
		return nil, err
	}
	settings := &config.Server{}
	settings.Server.Listen = cfg.Addr
	settings.Server.Auth.Key = cfg.AuthKey

	sessions := transport.NewSessionManager()
	connector := NewConnectorServiceWith(settings, sessions, nil, nil)
	srv := &EmbeddedServer{relayTCP: cfg.RelayTCP, connector: connector, sessions: sessions}
	if cfg.UserAddr != "" {
		srv.users = &embeddedUsers{sessions: sessions}
		users := transport.NewSessionManager()
		users.Auth = srv.users.handshake
		users.Streams = srv.userStream
		srv.userServer = tcp.NewServer(cfg.UserAddr, users, tcp.WithConnectionHandshake(srv.users.upgrade))
	}
	sessions.ClientReady = func(s *transport.Session) error {
		view := &EmbeddedSession{session: s}
		var err error
		if srv.users != nil {
			err = srv.users.register(view, cfg.OnConnect)
		} else if cfg.OnConnect != nil {
			err = cfg.OnConnect(view)
		}
		if err != nil {
			_ = s.Close()
		}
		return err
	}
	return srv, nil
}

// Start opens the configured listeners and starts device heartbeats.
func (s *EmbeddedServer) Start(ctx context.Context) error {
	if s.userServer == nil {
		return s.connector.Start(ctx)
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp4", s.userServer.Addr())
	if err != nil {
		return err
	}
	s.relay, err = dcutr.Listen(ln.Addr().String(), s.relayTCP)
	if err != nil {
		_ = ln.Close()
		return err
	}
	if err = s.connector.Start(ctx); err != nil {
		_ = ln.Close()
		return errors.Join(err, s.relay.Close())
	}
	if err = s.userServer.StartListener(ctx, ln); err != nil {
		return errors.Join(err, s.Stop(ctx))
	}
	return nil
}

// Stop drains both listeners and the Circuit Relay v2 host.
func (s *EmbeddedServer) Stop(ctx context.Context) error {
	if s.userServer == nil {
		return s.connector.Drain(ctx)
	}
	var relayErr error
	if s.relay != nil {
		relayErr = s.relay.Close()
	}
	return errors.Join(s.userServer.Stop(ctx), s.connector.Drain(ctx), s.userServer.Drain(ctx), relayErr)
}

// Addr returns the device listener address.
func (s *EmbeddedServer) Addr() string { return s.connector.Addr() }

// UserAddr returns the user listener address, or an empty string when disabled.
func (s *EmbeddedServer) UserAddr() string {
	if s.userServer == nil {
		return ""
	}
	return s.userServer.Addr()
}

// Session returns the latest registered session for a group and client name.
func (s *EmbeddedServer) Session(group, name string) (*EmbeddedSession, bool) {
	info, ok := s.sessions.SessionByName(group + ":" + name)
	if !ok {
		return nil, false
	}
	session := transport.ClientOf(info)
	if session == nil || session.IsClosed() {
		return nil, false
	}
	if u := s.users; u != nil {
		return u.current(session)
	}
	return &EmbeddedSession{session: session}, true
}

// EmbeddedSession exposes connection status and session credentials without internal types.
type EmbeddedSession struct {
	session *transport.Session
	key     string
	grant   *embeddedGrant
}

// UserKey returns this connection's ephemeral vn-v1 credential when enabled.
func (s *EmbeddedSession) UserKey() string { return s.key }

// Name returns the client-reported name.
func (s *EmbeddedSession) Name() string { return s.session.Info().Name }

// Group returns the client-reported group.
func (s *EmbeddedSession) Group() string { return s.session.Info().Group }

// Done closes on disconnect, or when a device grant expires or is revoked.
func (s *EmbeddedSession) Done() <-chan struct{} {
	if s.grant != nil {
		return s.grant.done
	}
	return s.session.CloseSignal()
}

// Close revokes a device grant or terminates a device session.
func (s *EmbeddedSession) Close() error {
	if s.grant != nil {
		s.grant.revoke()
		return nil
	}
	return s.session.Close()
}

// IsClosed reports disconnection or device grant revocation.
func (s *EmbeddedSession) IsClosed() bool {
	select {
	case <-s.Done():
		return true
	default:
		return s.session.IsClosed()
	}
}

// GrantDevice creates a single-use credential bound to the current device session.
func (s *EmbeddedServer) GrantDevice(group, name string, ttl time.Duration) (*EmbeddedSession, error) {
	if s.users == nil || ttl <= 0 || ttl > time.Minute {
		return nil, errors.New("invalid device grant")
	}
	view, ok := s.Session(group, name)
	if !ok {
		return nil, errors.New("client unavailable")
	}
	return s.users.grantDevice(view, ttl), nil
}

// LastHeartbeat returns the most recent successful heartbeat time.
func (s *EmbeddedSession) LastHeartbeat() time.Time { return s.session.LastHeartbeat() }

// Ping sends an application heartbeat and records the measured round-trip time.
func (s *EmbeddedSession) Ping(timeout time.Duration) (time.Duration, error) {
	rtt, err := s.session.PingRTT(timeout)
	if err == nil {
		s.session.RecordHeartbeat(rtt)
	}
	return rtt, err
}
