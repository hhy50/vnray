package core

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net"
	"sync"
	"time"

	"github.com/hhy50/vnray/internal/authkey"
	"github.com/hhy50/vnray/internal/logging"
	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/routine"
	"github.com/hhy50/vnray/internal/secure"
	"github.com/hhy50/vnray/internal/tcp"
	"github.com/hhy50/vnray/internal/transport"
)

type embeddedUsers struct {
	sessions     *transport.SessionManager
	registration sync.Mutex
	byID         sync.Map
	byName       sync.Map
}

func (u *embeddedUsers) register(view *EmbeddedSession, ready func(*EmbeddedSession) error) error {
	u.registration.Lock()
	defer u.registration.Unlock()
	var secret [32]byte
	rand.Read(secret[:])
	view.key = base64.RawURLEncoding.EncodeToString(secret[:])
	id := authkey.UserKey(view.key).ID()
	if !u.live(view) {
		return ErrAuthRejected
	}
	name := view.session.Info().ClientKey()
	old, replaced := u.byName.Swap(name, view)
	if replaced {
		_ = old.(*EmbeddedSession).Close()
	}
	u.byID.Store(id, view)
	routine.Go("embedded.user.revoke", func() {
		<-view.Done()
		u.byID.Delete(id)
		u.byName.CompareAndDelete(name, view)
	})
	if ready != nil {
		return ready(view)
	}
	return nil
}

func (u *embeddedUsers) live(view *EmbeddedSession) bool {
	exit, ok := u.sessions.Resolve(view.session.Info().ClientKey())
	return ok && exit == view.session && !view.IsClosed()
}

func (u *embeddedUsers) current(session *transport.Session) (*EmbeddedSession, bool) {
	v, ok := u.byName.Load(session.Info().ClientKey())
	if !ok {
		return nil, false
	}
	view := v.(*EmbeddedSession)
	return view, view.session == session && u.live(view)
}

func (u *embeddedUsers) lookup(id authkey.ID) (*EmbeddedSession, bool) {
	v, ok := u.byID.Load(id)
	if !ok {
		return nil, false
	}
	view := v.(*EmbeddedSession)
	return view, u.live(view)
}

func (s *EmbeddedServer) userStream(info *tcp.SessionInfo, stream tcp.Stream) error {
	_ = stream.SetDeadline(time.Now().Add(transport.TunnelTimeout))
	frame, err := protocol.NewDecoder(stream).ReadFrame()
	if err != nil {
		return err
	}
	switch frame.Type {
	case protocol.Ping:
		replyHeartbeat(info.Log, info.Remote, protocol.NewEncoder(stream), frame)
	case protocol.Punch:
		if frame.PayloadLen != 0 || frame.Flags != 0 {
			return protocol.ErrProtocol
		}
		if err := frame.CloseBody(); err != nil {
			return err
		}
		return s.punchDevice(info, stream)
	default:
		_ = frame.CloseBody()
		protocol.WriteReply(stream, protocol.ForwardResult, protocol.Reply{Reason: "P2P required"})
	}
	return nil
}

func (v *EmbeddedSession) authenticateUser(session tcp.Session) (tcp.SessionInfo, error) {
	stream, frame, err := initialFrame(session, protocol.UserAuth)
	if err != nil {
		return tcp.SessionInfo{}, err
	}
	defer stream.Close()
	payload, err := protocol.ReadPayload(frame)
	if err != nil {
		return tcp.SessionInfo{}, err
	}
	req, err := protocol.ParseUserAuthRequest(payload)
	if err != nil || req.Key != v.key || v.IsClosed() || !v.claim() {
		return tcp.SessionInfo{}, ErrAuthRejected
	}
	client := v.session.Info()
	routine.Go("embedded.user.control", func() {
		select {
		case <-v.Done():
			_ = session.Close()
		case <-session.CloseChan():
		}
	})
	protocol.WriteReply(stream, protocol.AuthResult, protocol.Reply{OK: true, Client: &client})
	return tcp.SessionInfo{
		Session: session, Remote: session.RemoteAddr().String(), Kind: tcp.KindUser,
		Name: client.ClientKey(),
		Log:  logging.NewScoped("", "client", client.ClientKey()),
		Meta: v,
	}, nil
}

func (u *embeddedUsers) upgrade(ctx context.Context, raw net.Conn) (net.Conn, error) {
	return secure.Server(ctx, raw, func(_ context.Context, id authkey.ID) (authkey.Key, error) {
		view, ok := u.lookup(id)
		if !ok {
			return authkey.Key{}, secure.ErrHandshake
		}
		return authkey.UserKey(view.key), nil
	}, true)
}

func (u *embeddedUsers) handshake(session tcp.Session) (tcp.SessionInfo, error) {
	conn, ok := tcp.Connection(session).(*secure.Conn)
	if !ok || !conn.Encrypted() {
		return tcp.SessionInfo{}, ErrAuthRejected
	}
	view, ok := u.lookup(conn.KeyID())
	if !ok {
		return tcp.SessionInfo{}, ErrAuthRejected
	}
	return view.authenticateUser(session)
}
