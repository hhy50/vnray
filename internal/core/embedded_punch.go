package core

import (
	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/rule"
	"github.com/hhy50/vnray/internal/tcp"
	"github.com/hhy50/vnray/internal/transport"
)

func (s *EmbeddedServer) punchDevice(info *tcp.SessionInfo, user tcp.Stream) error {
	reject := func(reason string) error {
		return protocol.WritePunch(user, protocol.PunchResult, protocol.PunchMessage{Reason: reason})
	}
	view := info.Meta.(*EmbeddedSession)
	client, ok := s.sessions.SessionByName(info.Name)
	if !ok || view.IsClosed() || transport.ClientOf(client) != view.session || !encryptedSession(client.Session) {
		return reject("device session changed")
	}
	if _, busy := s.active.LoadOrStore(info.Session, struct{}{}); busy {
		return reject("p2p already active")
	}
	defer s.active.Delete(info.Session)
	return servePunch(info.Context, info, user, client.Session, s.relay, rule.Rule{})
}
