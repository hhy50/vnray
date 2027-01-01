package dcutr

import (
	"net"
	"net/netip"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/p2p/transport/quicreuse"
	ma "github.com/multiformats/go-multiaddr"
	"github.com/pion/stun/v3"
)

func testQUIC(t *testing.T, d *discovery) host.Host {
	t.Helper()
	h, err := libp2p.New(append(options(libp2p.Transport(d.transport)), libp2p.ListenAddrStrings("/ip4/0.0.0.0/udp/0/quic-v1"), libp2p.DisableRelay())...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	return h
}

func TestSTUNListener(t *testing.T) {
	var d discovery
	h := testQUIC(t, &d)
	local, _, err := quicreuse.FromQuicMultiaddr(h.Network().ListenAddresses()[0])
	if err != nil {
		t.Fatal(err)
	}
	observed := ma.StringCast("/ip4/127.0.0.1/tcp/4567")
	servers := []string{"bad-port:0"}
	var sockets []*net.UDPConn
	for range 3 {
		s, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		servers = append(servers, s.LocalAddr().String())
		sockets = append(sockets, s)
	}
	stop := d.start(t.Context(), h, servers)
	defer stop()
	before := d.addresses(h, observed, false)
	for i, s := range sockets {
		_ = s.SetReadDeadline(time.Now().Add(time.Second))
		buf := make([]byte, 1500)
		n, src, err := s.ReadFromUDP(buf)
		if err != nil {
			t.Fatal(err)
		}
		var req stun.Message
		if src.Port != local.Port || stun.Decode(buf[:n], &req) != nil || req.Type != stun.BindingRequest {
			t.Fatal("binding did not use the QUIC listener")
		}
		mapping := stun.XORMappedAddress{IP: net.IPv4(8, 8, 8, 8), Port: 5000 + i%2}
		resp := stun.MustBuild(stun.NewTransactionIDSetter(req.TransactionID), stun.BindingSuccess, mapping, stun.Fingerprint)
		if _, err := s.WriteToUDP(resp.Raw, src); err != nil {
			t.Fatal(err)
		}
	}
	end := time.Now().Add(time.Second)
	for d.count() != 2 && time.Now().Before(end) {
		time.Sleep(5 * time.Millisecond)
	}
	after := d.addresses(h, observed, false)
	if d.count() != 2 || len(after) != len(before)+2 {
		t.Fatalf("expected two late unique mappings, got %d", d.count())
	}
	for _, want := range []string{observed.String(), "/ip4/8.8.8.8/udp/5000/quic-v1", "/ip4/8.8.8.8/udp/5001/quic-v1"} {
		if !slices.ContainsFunc(after, func(a ma.Multiaddr) bool { return a.String() == want }) {
			t.Fatalf("missing candidate %s", want)
		}
	}
}

func TestBindingValidation(t *testing.T) {
	var pending sync.Map
	src := netip.MustParseAddrPort("127.0.0.1:3478")
	id := stun.NewTransactionID()
	pending.Store(transaction{id, src}, struct{}{})
	response := func(ip string) []byte {
		return stun.MustBuild(stun.NewTransactionIDSetter(id), stun.BindingSuccess, stun.XORMappedAddress{IP: net.ParseIP(ip), Port: 5678}, stun.Fingerprint).Raw
	}
	valid := response("8.8.8.8")
	corrupt := slices.Clone(valid)
	corrupt[len(corrupt)-1] ^= 1
	for _, bad := range [][]byte{nil, valid[:8], corrupt, response("192.168.1.1"), response("127.0.0.1")} {
		if _, ok := binding(bad, src, &pending); ok {
			t.Fatal("accepted invalid STUN reply")
		}
	}
	if _, ok := binding(valid, netip.MustParseAddrPort("127.0.0.1:9999"), &pending); ok {
		t.Fatal("accepted different source")
	}
	if _, ok := binding(valid, src, &pending); !ok {
		t.Fatal("dropped valid reply")
	}
	if _, ok := binding(valid, src, &pending); ok {
		t.Fatal("accepted duplicate transaction")
	}
}

func TestSTUNConfig(t *testing.T) {
	relay := ma.StringCast("/ip4/127.0.0.1/udp/1234/quic-v1")
	t.Setenv("VNRAY_STUN_SERVERS", "off")
	if len(stunServers(relay)) != 0 {
		t.Fatal("STUN enabled with off")
	}
	t.Setenv("VNRAY_STUN_SERVERS", "host:1234,other:5678")
	if !slices.Equal(stunServers(relay), []string{"host:1234", "other:5678"}) {
		t.Fatal("custom list not applied")
	}
}

func TestPublicSTUN(t *testing.T) {
	if os.Getenv("VNRAY_TEST_PUBLIC_STUN") != "1" {
		t.Skip("opt-in network check")
	}
	for _, server := range stunServers(ma.StringCast("/ip4/8.8.8.8/udp/9000/quic-v1")) {
		t.Run(server, func(t *testing.T) {
			t.Parallel()
			var d discovery
			h := testQUIC(t, &d)
			stop := d.start(t.Context(), h, []string{server})
			defer stop()
			end := time.Now().Add(2100 * time.Millisecond)
			for d.count() == 0 && time.Now().Before(end) {
				time.Sleep(10 * time.Millisecond)
			}
			if d.count() == 0 {
				t.Error("no valid public mapping")
			}
		})
	}
}
