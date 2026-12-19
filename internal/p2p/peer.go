// Package p2p 在同一个 UDP 映射上建立双向认证的 QUIC 字节流。
package p2p

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/quic-go/quic-go"

	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/routine"
	"github.com/hhy50/vnray/internal/tcp"
)

// Timeout 是登记、互探与 QUIC 握手共用的时间上限。
const Timeout = 10 * time.Second

const probeInterval = 100 * time.Millisecond

// Dial 在已认证的用户控制流上申请直连。
func Dial(ctx context.Context, signal tcp.Stream) (tcp.Session, error) {
	if err := protocol.NewEncoder(signal).WriteFrame(protocol.NewBufferedFrame(protocol.Punch, nil)); err != nil {
		return nil, err
	}
	offer, err := protocol.ReadPunch(signal, protocol.Punch)
	if err != nil {
		return nil, err
	}
	return connect(ctx, signal, offer, false)
}

// Accept 在客户端接受服务端授权的直连。
func Accept(ctx context.Context, signal tcp.Stream, offer protocol.PunchMessage) (tcp.Session, error) {
	return connect(ctx, signal, offer, true)
}

func connect(ctx context.Context, signal tcp.Stream, offer protocol.PunchMessage, accept bool) (tcp.Session, error) {
	server, err := netip.ParseAddrPort(signal.RemoteAddr().String())
	if err != nil || !server.Addr().Unmap().Is4() || offer.Port == 0 || len(offer.Token) != sha256.Size {
		return nil, errors.New("p2p: invalid IPv4 rendezvous")
	}
	cert, err := certificate()
	if err != nil {
		return nil, err
	}
	socket, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return nil, err
	}
	link := &connection{transport: &quic.Transport{Conn: socket}}
	ready := false
	defer func() {
		if !ready {
			_ = link.Close()
		}
	}()
	fp := sha256.Sum256(cert.Certificate[0])
	if err := protocol.WritePunch(signal, protocol.Punch, protocol.PunchMessage{Fingerprint: fp[:]}); err != nil {
		return nil, err
	}
	addr := netip.AddrPortFrom(server.Addr().Unmap(), offer.Port)
	stop := repeat(ctx, func() { _, _ = socket.WriteToUDPAddrPort(offer.Token, addr) })
	result, err := protocol.ReadPunch(signal, protocol.PunchResult)
	stop()
	if err != nil {
		return nil, err
	}
	peer, err := netip.ParseAddrPort(result.Peer)
	if err != nil || !peer.Addr().Is4() || peer.Port() == 0 || len(result.Fingerprint) != sha256.Size || len(result.Token) != sha256.Size {
		return nil, errors.New("p2p: invalid peer")
	}
	if err := signal.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// 撤销授权也要打断还没完成的 QUIC 握手。
	link.signal = signal
	link.done = make(chan struct{})
	routine.Go("p2p.peer.control", func() {
		defer close(link.done)
		var end [1]byte
		_, _ = signal.Read(end[:])
		cancel()
		_ = socket.Close()
	})
	config := pinnedTLS(cert, result.Fingerprint)
	err = link.open(ctx, net.UDPAddrFromAddrPort(peer), config, result.Token, accept)
	if err != nil {
		return nil, fmt.Errorf("p2p: connect peer: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	mux := tcp.YamuxMuxer()
	newSession := mux.Client
	if accept {
		newSession = mux.Server
	}
	session, err := newSession(link, tcp.DefaultSessionConfig())
	if err != nil {
		return nil, err
	}
	ready = true
	return session, nil
}

func certificate() (tls.Certificate, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, priv)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}, nil
}

func pinnedTLS(cert tls.Certificate, fingerprint []byte) *tls.Config {
	return &tls.Config{
		Certificates:           []tls.Certificate{cert},
		NextProtos:             []string{"vnray-p2p/1"},
		MinVersion:             tls.VersionTLS13,
		ClientAuth:             tls.RequireAnyClientCert,
		SessionTicketsDisabled: true,
		// 临时证书没有公共 CA，双方仅信任加密控制流送达的本次指纹。
		InsecureSkipVerify: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 1 {
				sum := sha256.Sum256(state.PeerCertificates[0].Raw)
				if bytes.Equal(sum[:], fingerprint) {
					return nil
				}
			}
			return errors.New("p2p: untrusted peer certificate")
		},
	}
}

func repeat(ctx context.Context, send func()) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	routine.Go("p2p.peer.probe", func() {
		defer close(done)
		tick := time.NewTicker(probeInterval)
		defer tick.Stop()
		for {
			send()
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	})
	return func() { cancel(); <-done }
}

type connection struct {
	*quic.Stream
	transport *quic.Transport
	conn      *quic.Conn
	signal    tcp.Stream
	done      chan struct{}
	once      sync.Once
}

// LocalAddr 返回直连使用的本地地址。
func (c *connection) LocalAddr() net.Addr { return c.conn.LocalAddr() }

// RemoteAddr 返回直连的远端地址。
func (c *connection) RemoteAddr() net.Addr { return c.conn.RemoteAddr() }

// Close 幂等关闭 QUIC 连接和 UDP 套接字，等待控制流监听退出。
func (c *connection) Close() error {
	c.once.Do(func() {
		if c.conn != nil {
			_ = c.conn.CloseWithError(0, "")
		}
		_ = c.transport.Close()
		_ = c.transport.Conn.Close()
		if c.signal != nil {
			_ = c.signal.SetReadDeadline(time.Now())
			<-c.done
		}
	})
	return nil
}

func (c *connection) open(ctx context.Context, peer *net.UDPAddr, config *tls.Config, token []byte, accept bool) error {
	opts := &quic.Config{MaxIncomingStreams: 1, MaxIncomingUniStreams: -1, MaxIdleTimeout: 30 * time.Second}
	var err error
	if accept {
		listener, err := c.transport.Listen(config, opts)
		if err != nil {
			return err
		}
		defer listener.Close()
		probe := append([]byte{1}, token...)
		stop := repeat(ctx, func() { _, _ = c.transport.WriteTo(probe, peer) })
		c.conn, err = listener.Accept(ctx)
		stop()
		if err != nil {
			return err
		}
		c.Stream, err = c.conn.AcceptStream(ctx)
		if err != nil {
			return err
		}
	} else {
		peer = c.probe(ctx, peer, token)
		c.conn, err = c.transport.Dial(ctx, peer, config, opts)
		if err != nil {
			return err
		}
		c.Stream, err = c.conn.OpenStreamSync(ctx)
		if err != nil {
			return err
		}
	}
	// 首次写入才会在对端创建 QUIC 流，等认证完成的回执再交给 yamux。
	deadline, _ := ctx.Deadline()
	if err := c.Stream.SetDeadline(deadline); err != nil {
		return err
	}
	if !accept {
		if _, err := c.Write([]byte{1}); err != nil {
			return err
		}
	}
	var ack [1]byte
	if _, err := io.ReadFull(c, ack[:]); err != nil {
		return err
	}
	if ack[0] != 1 {
		return errors.New("invalid peer acknowledgement")
	}
	if accept {
		if _, err := c.Write(ack[:]); err != nil {
			return err
		}
	}
	return c.Stream.SetDeadline(time.Time{})
}

func (c *connection) probe(ctx context.Context, peer *net.UDPAddr, token []byte) *net.UDPAddr {
	ctx, cancel := context.WithTimeout(ctx, 4*probeInterval)
	defer cancel()
	request := append([]byte{0}, token...)
	stop := repeat(ctx, func() { _, _ = c.transport.WriteTo(request, peer) })
	defer stop()
	var packet [sha256.Size + 2]byte
	for {
		n, addr, err := c.transport.ReadNonQUICPacket(ctx, packet[:])
		if err != nil {
			return peer
		}
		// 部分 NAT 面向对端分配不同端口，后续 TLS 仍需核验对端指纹。
		if from, ok := addr.(*net.UDPAddr); ok && from.IP.Equal(peer.IP) &&
			n == len(request) && packet[0] == 1 && bytes.Equal(packet[1:n], token) {
			return from
		}
	}
}
