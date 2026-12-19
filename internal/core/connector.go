package core

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hhy50/vnray/internal/access"
	"github.com/hhy50/vnray/internal/config"
	"github.com/hhy50/vnray/internal/logging"
	"github.com/hhy50/vnray/internal/ratelimit"
	"github.com/hhy50/vnray/internal/routine"
	"github.com/hhy50/vnray/internal/tcp"
	"github.com/hhy50/vnray/internal/traffic"
	"github.com/hhy50/vnray/internal/transport"
)

// ConnectorService 提供客户端主端口与用户插件的会话处理。
// 它把认证与流处理委托给会话管理器（认证成功后由 SessionManager 登记），并驱动心跳、
// 把用户的转发流桥接到其绑定的客户端。会话登记表由 SessionManager 持有，本服务不另存副本。
type ConnectorService struct {
	server              *tcp.Server
	sessions            *transport.SessionManager
	limits              *ratelimit.Registry
	authKey             string
	transportEncryption atomic.Bool
	hub                 *forwardHub
	punch               *punchBroker
	// heartbeat 是当前心跳策略，运行期可经 ApplyHeartbeat 热改；heartbeatReload 唤醒调度协程。
	heartbeat       atomic.Pointer[HeartbeatOptions]
	heartbeatReload chan struct{}
	runCtx          context.Context
	cancel          context.CancelFunc
	heartbeatDone   chan struct{}
	pingWG          sync.WaitGroup
	// traffic 由装配层注入；为 nil 时不落库流量。
	traffic *traffic.Meter
	// clients 与 authKeys 是客户端记录、上报快照与接入密钥的入口；为 nil 时握手不带
	// 日志级别与下发快照、不持久化上报快照、按配置文件密钥校验。
	clients  *access.Clients
	authKeys *access.AuthKeys
	// rules 是用户出站规则表；nil 时不做规则判定。
	rules *ruleSet
}

// SetBindings 注入客户端记录与接入密钥访问服务；须在 Start 前调用。
func (s *ConnectorService) SetBindings(clients *access.Clients, authKeys *access.AuthKeys) {
	s.clients, s.authKeys = clients, authKeys
}

// SetRules 注入用户出站规则表；须在 Start 前调用，nil 表示不做规则判定。
func (s *ConnectorService) SetRules(rules *ruleSet) {
	s.rules = rules
	if s.hub != nil {
		s.hub.rules = rules
	}
}

// ApplyHeartbeat 热更新心跳策略；interval 或 timeout 非正数表示关闭心跳。
func (s *ConnectorService) ApplyHeartbeat(interval, timeout time.Duration) {
	s.heartbeat.Store(&HeartbeatOptions{Interval: interval, Timeout: timeout})
	select {
	case s.heartbeatReload <- struct{}{}:
	default:
	}
}

// ApplySessionConfig 热更新多路复用会话参数：仅对之后建立的新连接生效。
func (s *ConnectorService) ApplySessionConfig(cfg *tcp.SessionConfig) {
	s.server.SetSessionConfig(cfg)
}

// ApplyTransportEncryption 设置新连接握手后的加密模式，既有连接保持原模式。
func (s *ConnectorService) ApplyTransportEncryption(enabled bool) {
	s.transportEncryption.Store(enabled)
}

// SetExitResolver 覆盖出口解析器（含本机出口时由装配层注入）；须在 Start 前调用。
func (s *ConnectorService) SetExitResolver(r transport.ExitResolver) {
	if s.hub != nil {
		s.hub.exits = r
	}
}

// SetTraffic 注入流量记账器；hub 已建好时一并转交。
func (s *ConnectorService) SetTraffic(m *traffic.Meter) {
	s.traffic = m
	if s.hub != nil {
		s.hub.traffic = m
	}
}

// NewConnectorServiceWith 创建数据面服务；sessions 为会话管理器（登记与查询入口），
// clients 是客户端记录与上报快照入口，nil 表示握手不带日志级别与下发快照；
// 接入密钥另经 SetBindings 注入，limits 为 nil 时不启用限速。opts 供测试注入多路复用参数。
// 心跳初始为内置默认策略（启用、5s/3s），由装配层按运行时服务配置经 ApplyHeartbeat 覆盖。
func NewConnectorServiceWith(cfg *config.Server, sessions *transport.SessionManager, clients *access.Clients, limits *ratelimit.Registry, opts ...tcp.Option) *ConnectorService {
	s := &ConnectorService{
		sessions:        sessions,
		limits:          limits,
		authKey:         cfg.Server.Auth.Key,
		clients:         clients,
		heartbeatReload: make(chan struct{}, 1),
	}
	hb := config.DefaultHeartbeat()
	s.ApplyTransportEncryption(true)
	s.heartbeat.Store(&HeartbeatOptions{Interval: hb.Interval.Std(), Timeout: hb.Timeout.Std()})
	// exits 默认为会话管理器（仅远程会话）；装配层可经 SetExitResolver 附带本机出口。
	if clients != nil {
		s.hub = &forwardHub{exits: sessions, limits: limits}
	}
	// 认证与流处理是业务决策，注入给管理器；登记/注销/索引由管理器负责。
	sessions.Auth = s.Handshake
	sessions.Streams = s.onStreamOpen
	opts = append(opts, tcp.WithConnectionHandshake(s.upgradeConnection))
	s.server = tcp.NewServer(cfg.Server.Listen, sessions, opts...)
	return s
}

// Name 返回服务名，用于启动日志与诊断。
func (s *ConnectorService) Name() string { return "ConnectorService" }

// Addr 返回实际监听地址；启动前返回构造时传入的地址（传 ":0" 时 Start 后取真实端口）。
func (s *ConnectorService) Addr() string { return s.server.Addr() }

// Start 启动接入，并以组件 ctx 驱动心跳调度。
func (s *ConnectorService) Start(ctx context.Context) error {
	if s.runCtx != nil {
		return errors.New("connector: already started")
	}
	s.runCtx, s.cancel = context.WithCancel(ctx)
	if err := s.server.Start(s.runCtx); err != nil {
		s.cancel()
		s.runCtx = nil
		return err
	}
	s.heartbeatDone = make(chan struct{})
	routine.Go("core.connector.heartbeat", func() {
		defer close(s.heartbeatDone)
		s.runHeartbeatScheduler(s.runCtx)
		s.pingWG.Wait()
	})
	return nil
}

func (s *ConnectorService) context() context.Context {
	return s.runCtx
}

// Drain 实现 extension.Drainer：关监听，再由管理器关掉全部已授权会话并停止登记。
func (s *ConnectorService) Drain(ctx context.Context) error {
	cancel, done := s.cancel, s.heartbeatDone
	if cancel != nil {
		cancel()
	}
	err := s.server.Stop(ctx)
	s.sessions.Close()
	err = errors.Join(err, s.server.Drain(ctx))
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			err = errors.Join(err, ctx.Err())
		}
	}
	return err
}

// onStreamOpen 分派客户端配置上报与用户转发流。
func (s *ConnectorService) onStreamOpen(info *tcp.SessionInfo, stream tcp.Stream) error {
	if info.Kind == tcp.KindClient {
		return s.handleClientReport(info, stream)
	}
	if s.hub == nil {
		logging.Warnf("user stream without forward hub, remote=%s", stream.RemoteAddr().String())
		return nil
	}
	// 用户会话的 Meta 是握手时记下的 UserMeta：限速与审计按 user_key 标识用户，
	// 出站规则按其中记下的规则名判定。
	meta, _ := info.Meta.(transport.UserMeta)
	defer meta.Stats.OpenStream().CloseStream()
	s.handleUserStream(info, meta, stream)
	return nil
}
