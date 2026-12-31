package p2p

import (
	"net"
	"net/netip"
	"testing"
)

func TestLANCandidates(t *testing.T) {
	nets := localNetworks{netip.MustParsePrefix("192.168.0.1/24")}
	matches := nets.match([]string{"127.0.0.1:2222", "192.168.1.1:3000", "192.168.0.1:2222", "192.168.0.2:40000", "192.168.0.3:0"})
	if len(matches) != 1 || !matchesLAN(&net.UDPAddr{IP: net.IPv4(192, 168, 0, 2), Port: 40000}, matches) || matchesLAN(&net.UDPAddr{IP: net.IPv4(192, 168, 0, 2), Port: 40001}, matches) {
		t.Fatal(matches)
	}
}
