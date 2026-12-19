package p2p

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quic-go/quic-go"

	"github.com/hhy50/vnray/internal/protocol"
)

func newTestSocket(t *testing.T) *net.UDPConn {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestPunchBehindNAT(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	inside := [2]*net.UDPConn{newTestSocket(t), newTestSocket(t)}
	outside := [2]*net.UDPConn{newTestSocket(t), newTestSocket(t)}
	payload := []byte("vnray-private-application-payload")
	var opened [2]atomic.Int64
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 65535)
			for {
				n, from, err := outside[1-i].ReadFromUDP(buf)
				if err != nil {
					return
				}
				if from.String() != inside[i].LocalAddr().String() {
					t.Errorf("unexpected socket %v", from)
					return
				}
				if bytes.Contains(buf[:n], payload) {
					t.Error("plaintext on peer path")
				}
				// 模拟两端端口受限 NAT，并丢弃双方的第一个探测包。
				if opened[i].Add(1) == 1 || opened[1-i].Load() == 0 {
					continue
				}
				_, _ = outside[i].WriteTo(buf[:n], inside[1-i].LocalAddr())
			}
		}()
	}
	defer func() {
		for _, conn := range outside {
			_ = conn.Close()
		}
		wg.Wait()
	}()
	var cert [2]tls.Certificate
	var fp [2][sha256.Size]byte
	for i := range 2 {
		var err error
		cert[i], err = certificate()
		if err != nil {
			t.Fatal(err)
		}
		fp[i] = sha256.Sum256(cert[i].Certificate[0])
	}
	token := make([]byte, sha256.Size)
	rand.Read(token)
	var links [2]*connection
	results := make(chan error, 2)
	for i := range 2 {
		links[i] = &connection{transport: &quic.Transport{Conn: inside[i]}}
		go func() {
			results <- links[i].open(ctx, outside[1-i].LocalAddr().(*net.UDPAddr), pinnedTLS(cert[i], fp[1-i][:]), token, i == 1)
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	for _, link := range links {
		defer link.Close()
	}
	if t.Failed() {
		return
	}
	deadline, _ := ctx.Deadline()
	_ = links[1].SetReadDeadline(deadline)
	if _, err := links[0].Write(payload); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(links[1], got); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("read %q: %v", got, err)
	}
}

func TestPeerPin(t *testing.T) {
	cert, err := certificate()
	if err != nil {
		t.Fatal(err)
	}
	other, err := certificate()
	if err != nil {
		t.Fatal(err)
	}
	pin := sha256.Sum256(cert.Certificate[0])
	conf := pinnedTLS(other, pin[:])
	if conf.ClientAuth != tls.RequireAnyClientCert || conf.VerifyConnection(tls.ConnectionState{}) == nil {
		t.Fatal("client certificate not required")
	}
	for _, tc := range []struct {
		cert  tls.Certificate
		valid bool
	}{{cert, true}, {other, false}} {
		leaf, err := x509.ParseCertificate(tc.cert.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		err = conf.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}})
		if (err == nil) != tc.valid {
			t.Fatalf("valid=%t: %v", tc.valid, err)
		}
	}
}

type testSignal struct{ net.Conn }

// ID 返回测试控制流编号。
func (testSignal) ID() uint32 { return 1 }

// RemoteAddr 模拟控制连接的 TCP 远端。
func (testSignal) RemoteAddr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1} }

func TestControlClosedDuringPunch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	server, peer := newTestSocket(t), newTestSocket(t)
	for _, conn := range []interface{ SetDeadline(time.Time) error }{left, right, server, peer} {
		if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	token := make([]byte, sha256.Size)
	rand.Read(token)
	offer := protocol.PunchMessage{Port: uint16(server.LocalAddr().(*net.UDPAddr).Port), Token: token}
	done := make(chan error, 1)
	go func() {
		session, err := Accept(ctx, testSignal{left}, offer)
		if session != nil {
			_ = session.Close()
		}
		done <- err
	}()
	msg, err := protocol.ReadPunch(right, protocol.Punch)
	if err != nil {
		t.Fatal(err)
	}
	var packet [128]byte
	n, registered, err := server.ReadFromUDP(packet[:])
	if err != nil || !bytes.Equal(packet[:n], token) {
		t.Fatalf("bad registration: %v", err)
	}
	result := protocol.PunchMessage{Token: token, Peer: peer.LocalAddr().String(), Fingerprint: msg.Fingerprint}
	if err := protocol.WritePunch(right, protocol.PunchResult, result); err != nil {
		t.Fatal(err)
	}
	n, from, err := peer.ReadFromUDP(packet[:])
	if err != nil || from.String() != registered.String() || n != 1+len(token) || !bytes.Equal(packet[1:n], token) {
		t.Fatalf("punch socket %v, want %v: %v", from, registered, err)
	}
	_ = right.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("established session after cancellation")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("QUIC accept outlived control stream")
	}
}
