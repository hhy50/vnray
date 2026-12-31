package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/hhy50/vnray/internal/access"
	"github.com/hhy50/vnray/internal/eventbus"
	"github.com/hhy50/vnray/internal/logging"
	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/routine"
	"github.com/hhy50/vnray/internal/rule"
	"github.com/hhy50/vnray/internal/secure"
	"github.com/hhy50/vnray/internal/store"
	"github.com/hhy50/vnray/internal/tcp"
	"github.com/hhy50/vnray/internal/transport"
)

const punchTimeout = 5 * time.Second

type punchBroker struct {
	addr    string
	users   *access.Users
	conn    net.PacketConn
	done    chan struct{}
	pending sync.Map
	active  sync.Map
}

type punchLease struct {
	key, client, rule string
	cancel            context.CancelFunc
}

type registration struct {
	ip   netip.Addr
	addr chan netip.AddrPort
}

// Name 返回打洞服务名。
func (b *punchBroker) Name() string { return "p2p" }

// Start 启动 UDP 登记监听。
func (b *punchBroker) Start(ctx context.Context) error {
	var lc net.ListenConfig
	conn, err := lc.ListenPacket(ctx, "udp4", b.addr)
	if err != nil {
		return err
	}
	b.conn = conn
	b.done = make(chan struct{})
	routine.Go("core.p2p.register", func() {
		defer close(b.done)
		var packet [65535]byte
		for {
			n, from, err := conn.ReadFrom(packet[:])
			if err != nil {
				if !errors.Is(err, net.ErrClosed) {
					logging.Warn("p2p: udp registration stopped", "err", err)
				}
				return
			}
			if n != sha256.Size {
				continue
			}
			token := [sha256.Size]byte(packet[:n])
			value, ok := b.pending.Load(token)
			if !ok {
				continue
			}
			reg := value.(registration)
			addr := from.(*net.UDPAddr).AddrPort()
			if addr.Addr().Unmap() == reg.ip && b.pending.CompareAndDelete(token, reg) {
				reg.addr <- netip.AddrPortFrom(reg.ip, addr.Port())
			}
		}
	})
	return nil
}

// Drain 幂等关闭 UDP 登记监听并等待退出。
func (b *punchBroker) Drain(ctx context.Context) error {
	if b.conn == nil {
		return nil
	}
	_ = b.conn.Close()
	select {
	case <-b.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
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
	if b == nil || !encryptedSession(info.Session) {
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
	handshake, finish := context.WithTimeout(ctx, punchTimeout)
	defer finish()
	exit, err := tcp.OpenStreamContext(handshake, client.Session)
	if err != nil {
		reject("cannot contact client")
		return
	}
	defer exit.Close()
	deadline, _ := handshake.Deadline()
	if err := exit.SetDeadline(deadline); err != nil {
		reject("client unavailable")
		return
	}
	done := make(chan struct{})
	routine.Go("core.p2p.cancel", func() {
		defer close(done)
		<-ctx.Done()
		_ = exit.SetDeadline(time.Now())
		_ = user.SetDeadline(time.Now())
	})
	defer func() { cancel(); <-done }()
	if err := b.exchange(handshake, user, exit, policy); err != nil {
		reject("udp registration failed")
		info.Log.Warn("p2p: matchmaking failed", "client", info.Name, "err", err)
		return
	}
	finish()
	if err := exit.SetDeadline(time.Time{}); err != nil || ctx.Err() != nil {
		return
	}
	// 客户端关闭信令流即归还授权，服务端撤销时由上方取消监听解除阻塞。
	var end [1]byte
	_, _ = exit.Read(end[:])
}

func (b *punchBroker) exchange(ctx context.Context, user, client tcp.Stream, policy rule.Rule) error {
	streams := []tcp.Stream{user, client}
	var results [2]protocol.PunchMessage
	var local [2][]string
	var ips [2]netip.Addr
	var mapped [2]chan netip.AddrPort
	for i, stream := range streams {
		addr, err := netip.ParseAddrPort(stream.RemoteAddr().String())
		if err != nil || !addr.Addr().Unmap().Is4() {
			return errors.New("p2p requires IPv4 control connections")
		}
		var token [sha256.Size]byte
		rand.Read(token[:])
		mapped[i] = make(chan netip.AddrPort, 1)
		b.pending.Store(token, registration{ip: addr.Addr().Unmap(), addr: mapped[i]})
		defer b.pending.Delete(token)
		offer := protocol.PunchMessage{Port: uint16(b.conn.LocalAddr().(*net.UDPAddr).Port), Token: token[:]}
		if i == 1 {
			offer.Reject, offer.Direct = policy.Reject, policy.Direct
		}
		if err := protocol.WritePunch(stream, protocol.Punch, offer); err != nil {
			return err
		}
	}
	probe := make([]byte, sha256.Size)
	rand.Read(probe)
	for i, stream := range streams {
		msg, err := protocol.ReadPunch(stream, protocol.Punch)
		if err != nil || len(msg.PeerID) > 128 {
			return errors.New("invalid punch identity")
		}
		id, err := peer.Decode(msg.PeerID)
		if err != nil || (i == 1 && results[1].PeerID == id.String()) {
			return errors.New("invalid punch peer ID")
		}
		select {
		case addr := <-mapped[i]:
			ips[i] = addr.Addr()
			if len(msg.LAN) <= 8 {
				local[i] = msg.LAN
			}
			results[1-i] = protocol.PunchMessage{Peer: addr.String(), PeerID: id.String(), Token: probe}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if ips[0] == ips[1] && len(local[0]) > 0 && len(local[1]) > 0 {
		results[0].LAN, results[1].LAN = local[1], local[0]
	}
	if err := protocol.WritePunch(client, protocol.PunchResult, results[1]); err != nil {
		return err
	}
	return protocol.WritePunch(user, protocol.PunchResult, results[0])
}
