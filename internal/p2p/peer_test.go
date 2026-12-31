package p2p

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	ic "github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"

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
	for _, mode := range []string{"restricted", "remapped", "lan"} {
		t.Run(mode, func(t *testing.T) { testPunchPath(t, mode) })
	}
}

func testPunchPath(t *testing.T, mode string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	links, ids := testLinks(t)
	var inside [2]*net.UDPAddr
	for i, l := range links {
		inside[i] = &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: l.packets.LocalAddr().(*net.UDPAddr).Port}
	}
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
				if from.String() != inside[i].String() {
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
				_, _ = outside[i].WriteTo(buf[:n], inside[1-i])
			}
		}()
	}
	defer func() {
		for _, conn := range outside {
			_ = conn.Close()
		}
		wg.Wait()
	}()
	token := make([]byte, sha256.Size)
	rand.Read(token)
	var remote [2]*net.UDPAddr
	var lan [2][]*net.UDPAddr
	for i := range 2 {
		remote[i] = outside[1-i].LocalAddr().(*net.UDPAddr)
		if mode == "lan" {
			lan[i] = []*net.UDPAddr{inside[1-i]}
			remote[i] = newTestSocket(t).LocalAddr().(*net.UDPAddr)
		}
	}
	if mode == "remapped" {
		// 第一个登记地址失效，用户只能从设备主动发来的探测包学习新端口。
		remote[0] = newTestSocket(t).LocalAddr().(*net.UDPAddr)
		opened[0].Store(2)
	}
	var sessions [2]*quicSession
	results := make(chan error, 2)
	for i := range 2 {
		go func() {
			var err error
			sessions[i], err = links[i].open(ctx, ids[1-i], remote[i], token, i == 1, lan[i])
			results <- err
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
	want := outside[1].LocalAddr().String()
	if mode == "lan" {
		want = inside[1].String()
	}
	if sessions[0].RemoteAddr().String() != want {
		t.Fatalf("dialed %s, want %s", sessions[0].RemoteAddr(), want)
	}
	deadline, _ := ctx.Deadline()
	client, err := sessions[0].OpenStreamContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err = client.Write(payload); err != nil {
		t.Fatal(err)
	}
	_ = sessions[1].SetDeadline(deadline)
	server, err := sessions[1].AcceptStream()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if client.ID() != server.ID() || client.ID() != 4 {
		t.Fatalf("expected native stream 4, got %d and %d", client.ID(), server.ID())
	}
	_ = server.SetReadDeadline(deadline)
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(server, got); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("read %q: %v", got, err)
	}
}

func testLinks(t *testing.T) ([2]*libLink, [2]peer.ID) {
	t.Helper()
	var links [2]*libLink
	var ids [2]peer.ID
	for i := range 2 {
		key, pub, err := ic.GenerateEd25519Key(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		ids[i], err = peer.IDFromPublicKey(pub)
		if err != nil {
			t.Fatal(err)
		}
		links[i] = &libLink{}
		t.Cleanup(func() { _ = links[i].Close() })
		if err = links[i].listen(key); err != nil {
			t.Fatal(err)
		}
	}
	return links, ids
}

func TestPeerPin(t *testing.T) {
	links, ids := testLinks(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	token := make([]byte, 32)
	rand.Read(token)
	done := make(chan error, 1)
	addr := func(i int) *net.UDPAddr {
		return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: links[i].packets.LocalAddr().(*net.UDPAddr).Port}
	}
	go func() { _, err := links[1].open(ctx, ids[0], addr(0), token, true, nil); done <- err }()
	if _, err := links[0].open(ctx, ids[0], addr(1), token, false, nil); err == nil || ctx.Err() != nil {
		t.Fatalf("identity mismatch not rejected at handshake: %v", err)
	}
	cancel()
	if err := <-done; err == nil {
		t.Fatal("unexpected connection")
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
	if msg.PeerID == "" {
		t.Fatal("missing peer ID")
	}
	_, ids := testLinks(t)
	result := protocol.PunchMessage{Token: token, Peer: peer.LocalAddr().String(), PeerID: ids[0].String()}
	if err := protocol.WritePunch(right, protocol.PunchResult, result); err != nil {
		t.Fatal(err)
	}
	n, from, err := peer.ReadFromUDP(packet[:])
	for n == 64 && err == nil {
		n, from, err = peer.ReadFromUDP(packet[:])
	}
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
