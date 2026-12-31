package p2p

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"sync"
	"time"

	ic "github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/transport"
	lpquic "github.com/libp2p/go-libp2p/p2p/transport/quic"
	"github.com/libp2p/go-libp2p/p2p/transport/quicreuse"
	"github.com/quic-go/quic-go"

	"github.com/hhy50/vnray/internal/routine"
)

type libLink struct {
	manager       *quicreuse.ConnManager
	listener      transport.Listener
	tr            transport.Transport
	packets       net.PacketConn
	conn          transport.CapableConn
	once          sync.Once
	interruptOnce sync.Once
	stopControl   func()
}

// Close 在释放 UDP 端口前先通知 QUIC 对端。
func (l *libLink) Close() error {
	l.once.Do(func() {
		if l.conn != nil {
			_ = l.conn.Close()
		}
		if l.stopControl != nil {
			l.stopControl()
		}
		if l.listener != nil {
			_ = l.listener.Close()
		}
		l.interrupt()
	})
	return nil
}

// 撤销时握手可能仍在进行，关闭监听端口唤醒所有等待者。
func (l *libLink) interrupt() {
	l.interruptOnce.Do(func() {
		if l.packets != nil {
			_ = l.packets.Close()
		}
		if l.manager != nil {
			_ = l.manager.Close()
		}
	})
}

// UDP 登记和 QUIC 必须复用同一个本地端口。
func (l *libLink) listen(key ic.PrivKey) error {
	var reset quic.StatelessResetKey
	var token quic.TokenGeneratorKey
	rand.Read(reset[:])
	rand.Read(token[:])
	var err error
	l.manager, err = quicreuse.NewConnManager(reset, token)
	if err != nil {
		return err
	}
	l.tr, err = lpquic.NewTransport(key, l.manager, nil, nil, nil)
	if err != nil {
		return err
	}
	addr, err := quicreuse.ToQuicMultiaddr(&net.UDPAddr{IP: net.IPv4zero}, quic.Version1)
	if err != nil {
		return err
	}
	l.listener, err = l.tr.Listen(addr)
	if err != nil {
		return err
	}
	l.packets, err = l.manager.SharedNonQUICPacketConn("udp4", l.listener.Addr().(*net.UDPAddr))
	return err
}

func (l *libLink) open(ctx context.Context, id peer.ID, remote *net.UDPAddr, token []byte, accept bool, lan []*net.UDPAddr) (*quicSession, error) {
	var err error
	if accept {
		l.conn, err = l.accept(ctx, id, remote, token, lan)
	} else {
		remote = l.selectAddr(ctx, remote, token, lan)
		addr, e := quicreuse.ToQuicMultiaddr(remote, quic.Version1)
		if e != nil {
			return nil, e
		}
		l.conn, err = l.tr.Dial(network.WithSimultaneousConnect(ctx, true, "vnray"), addr, id)
	}
	if err != nil {
		return nil, err
	}
	if l.conn.RemotePeer() != id {
		return nil, errors.New("p2p: unexpected libp2p peer")
	}
	session := &quicSession{link: l}
	if !l.conn.As(&session.conn) {
		return nil, errors.New("p2p: libp2p transport has no native QUIC connection")
	}
	if err := session.confirm(ctx, accept); err != nil {
		return nil, err
	}
	return session, nil
}

func (l *libLink) selectAddr(ctx context.Context, remote *net.UDPAddr, token []byte, lan []*net.UDPAddr) *net.UDPAddr {
	deadline := time.Now().Add(2 * probeInterval)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = l.packets.SetReadDeadline(deadline)
	request := append([]byte{0}, token...)
	stop := repeat(ctx, func() {
		for _, addr := range lan {
			_, _ = l.packets.WriteTo(request, addr)
		}
		_, _ = l.packets.WriteTo(request, remote)
	})
	defer stop()
	return probeReply(remote, token, lan, l.packets.ReadFrom)
}

func (l *libLink) accept(ctx context.Context, id peer.ID, remote *net.UDPAddr, token []byte, lan []*net.UDPAddr) (transport.CapableConn, error) {
	addr, err := quicreuse.ToQuicMultiaddr(remote, quic.Version1)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	probe := append([]byte{1}, token...)
	stop := repeat(ctx, func() {
		for _, a := range lan {
			_, _ = l.packets.WriteTo(probe, a)
		}
		_, _ = l.packets.WriteTo(probe, remote)
	})
	defer stop()
	incoming := make(chan transport.CapableConn)
	var wg sync.WaitGroup
	wg.Add(2)
	defer func() {
		cancel()
		_ = l.listener.Close()
		wg.Wait()
		l.listener = nil
	}()
	deliver := func(conn transport.CapableConn) {
		select {
		case incoming <- conn:
		case <-ctx.Done():
			_ = conn.Close()
		}
	}
	// libp2p 把匹配公网地址的入站连接交给 Dial，局域网和端口重映射由 Accept 接收。
	routine.Go("p2p.lib.punch", func() {
		defer wg.Done()
		conn, e := l.tr.Dial(network.WithSimultaneousConnect(ctx, false, "vnray"), addr, id)
		if e == nil {
			deliver(conn)
		}
	})
	routine.Go("p2p.lib.accept", func() {
		defer wg.Done()
		for {
			conn, e := l.listener.Accept()
			if e != nil {
				return
			}
			if conn.RemotePeer() != id {
				_ = conn.Close()
				continue
			}
			deliver(conn)
			return
		}
	})
	select {
	case conn := <-incoming:
		return conn, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
