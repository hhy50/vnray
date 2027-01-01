package core

import (
	"context"
	"sync"
	"time"

	"github.com/hhy50/vnray/internal/access"
	"github.com/hhy50/vnray/internal/dcutr"
	"github.com/hhy50/vnray/internal/eventbus"
	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/routine"
	"github.com/hhy50/vnray/internal/rule"
	"github.com/hhy50/vnray/internal/secure"
	"github.com/hhy50/vnray/internal/store"
	"github.com/hhy50/vnray/internal/tcp"
	"github.com/hhy50/vnray/internal/transport"
)

type punchBroker struct {
	addr   string
	users  *access.Users
	relay  *dcutr.Relay
	active sync.Map
}

type punchLease struct {
	key, client, rule string
	cancel            context.CancelFunc
}

// Name 返回打洞服务名。
func (b *punchBroker) Name() string { return "p2p" }

// Start 启动授权的 DCUtR 协调服务。
func (b *punchBroker) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	relay, err := dcutr.Listen(b.addr, 0)
	if err != nil {
		return err
	}
	b.relay = relay
	return nil
}

// Drain 撤销会话并关闭协调服务。
func (b *punchBroker) Drain(context.Context) error {
	if b.relay == nil {
		return nil
	}
	b.revoke(func(*punchLease) bool { return true })
	return b.relay.Close()
}

func (b *punchBroker) revoke(match func(*punchLease) bool) {
	b.active.Range(func(_, value any) bool {
		lease := value.(*punchLease)
		if match(lease) {
			lease.cancel()
		}
		return true
	})
}

func (b *punchBroker) watch(clients *access.Clients, rules *ruleSet) {
	b.users.Watch(func(e eventbus.UserEvent) {
		if e.Protocol == store.ProtocolVNV1 {
			b.revoke(func(l *punchLease) bool { return l.key == e.Key })
		}
	})
	clients.WatchClient(func(e eventbus.ClientEvent) {
		b.revoke(func(l *punchLease) bool { return l.client == e.Key })
	})
	rules.onChange = func(name string) {
		b.revoke(func(l *punchLease) bool { return l.rule == name })
	}
}

func encryptedSession(s tcp.Session) bool {
	conn, ok := tcp.Connection(s).(*secure.Conn)
	return ok && conn.Encrypted()
}

func (s *ConnectorService) handlePunch(info *tcp.SessionInfo, user tcp.Stream) {
	b := s.punch
	reject := func(reason string) {
		_ = protocol.WritePunch(user, protocol.PunchResult, protocol.PunchMessage{Reason: reason})
	}
	if b == nil || b.relay == nil || !encryptedSession(info.Session) {
		reject("p2p requires server.p2p_listen and encrypted user control")
		return
	}
	meta := info.Meta.(transport.UserMeta)
	ctx, cancel := context.WithCancel(info.Context)
	defer cancel()
	name := meta.Rule
	if name == "" {
		name = rule.NameDefault
	}
	lease := &punchLease{key: meta.Key, client: info.Name, rule: name, cancel: cancel}
	if _, exists := b.active.LoadOrStore(info.Session, lease); exists {
		reject("p2p already active")
		return
	}
	defer b.active.Delete(info.Session)

	// 先订阅撤销，再读取绑定和规则，避免使用变更前的快照建立新连接。
	account, ok := b.users.LookupUser(ctx, store.ProtocolVNV1, meta.Key)
	if !ok || account.Status != store.UserEnabled || account.Client != info.Name || account.Config.Rule != meta.Rule {
		reject("user binding changed")
		return
	}
	client, ok := s.sessions.SessionByName(info.Name)
	if !ok || transport.ClientOf(client) == nil || !encryptedSession(client.Session) {
		reject("p2p requires an online client with encrypted control")
		return
	}
	row, ok := s.clients.LookupClient(ctx, info.Name)
	if !ok {
		reject("client configuration unavailable")
		return
	}
	if row.ServerConfig.Concurrency > 0 || transport.ClientOf(client).ClientConcurrency() > 0 ||
		account.Config.UpLimit > 0 || account.Config.DownLimit > 0 {
		reject("server limits require relay")
		return
	}
	var policy rule.Rule
	if compiled, exists := s.rules.compiled.Load(name); exists {
		policy = compiled.(*rule.Compiled).Rule()
	}
	_ = servePunch(ctx, info, user, client.Session, b.relay, policy)
}

func servePunch(ctx context.Context, info *tcp.SessionInfo, user tcp.Stream, client tcp.Session, relay *dcutr.Relay, policy rule.Rule) error {
	reject := func(reason string) error {
		return protocol.WritePunch(user, protocol.PunchResult, protocol.PunchMessage{Reason: reason})
	}
	handshake, finish := context.WithTimeout(ctx, 8*time.Second)
	defer finish()
	exit, err := tcp.OpenStreamContext(handshake, client)
	if err != nil {
		return reject("cannot contact client")
	}
	defer exit.Close()
	deadline, _ := handshake.Deadline()
	if err := user.SetDeadline(deadline); err != nil {
		return err
	}
	if err := exit.SetDeadline(deadline); err != nil {
		return reject("client unavailable")
	}

	// 撤销需要同时中断配对与会话存活检查。
	stop := make(chan struct{})
	done := make(chan struct{})
	routine.Go("core.dcutr.cancel", func() {
		defer close(done)
		select {
		case <-ctx.Done():
			_ = exit.SetDeadline(time.Now())
			_ = user.SetDeadline(time.Now())
		case <-stop:
		}
	})
	defer func() {
		close(stop)
		<-done
	}()
	revoke, err := relay.Exchange(handshake, user, exit, policy)
	if err != nil {
		info.Log.Warn("p2p: matchmaking failed", "client", info.Name, "err", err)
		return reject("DCUtR relay registration failed")
	}
	defer revoke()
	finish()
	if err := exit.SetDeadline(time.Time{}); err != nil {
		return err
	}
	if ctx.Err() == nil {
		var end [1]byte
		_, _ = exit.Read(end[:])
	}
	return nil
}
