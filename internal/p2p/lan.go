package p2p

import (
	"net"
	"net/netip"
)

type localNetworks []netip.Prefix

func lanInterfaces() localNetworks {
	var networks localNetworks
	addrs, _ := net.InterfaceAddrs()
	for _, addr := range addrs {
		p, err := netip.ParsePrefix(addr.String())
		if err == nil && p.Addr().Is4() && p.Addr().IsPrivate() && p.Bits() < 32 {
			networks = append(networks, p)
			if len(networks) == 8 {
				break
			}
		}
	}
	return networks
}

func (nets localNetworks) endpoints(port uint16) []string {
	var candidates []string
	for _, p := range nets {
		candidates = append(candidates, netip.AddrPortFrom(p.Addr(), port).String())
	}
	return candidates
}

func (nets localNetworks) match(candidates []string) []*net.UDPAddr {
	var matches []*net.UDPAddr
	if len(candidates) > 8 {
		return nil
	}
	for _, raw := range candidates {
		ap, err := netip.ParseAddrPort(raw)
		if err != nil || !ap.Addr().Is4() || !ap.Addr().IsPrivate() || ap.Port() == 0 {
			continue
		}
		for _, p := range nets {
			if p.Contains(ap.Addr()) && p.Addr() != ap.Addr() {
				matches = append(matches, net.UDPAddrFromAddrPort(ap))
				break
			}
		}
	}
	return matches
}

func matchesLAN(from *net.UDPAddr, lan []*net.UDPAddr) bool {
	for _, addr := range lan {
		if from.Port == addr.Port && from.IP.Equal(addr.IP) {
			return true
		}
	}
	return false
}
