package dcutr

import (
	"context"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p/core/connmgr"
	ic "github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/pnet"
	"github.com/libp2p/go-libp2p/core/transport"
	quic "github.com/libp2p/go-libp2p/p2p/transport/quic"
	"github.com/libp2p/go-libp2p/p2p/transport/quicreuse"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"
	"github.com/pion/stun/v3"

	"github.com/hhy50/vnray/internal/logging"
	"github.com/hhy50/vnray/internal/routine"
)

func stunServers(relay ma.Multiaddr) []string {
	if value, ok := os.LookupEnv("VNRAY_STUN_SERVERS"); ok {
		if value == "off" || value == "" {
			return nil
		}
		servers := strings.Split(value, ",")
		return servers[:min(6, len(servers))]
	}
	if manet.IsIPLoopback(relay) {
		return nil
	}
	return []string{"stun.miwifi.com:3478", "stun.cloudflare.com:3478", "stun.l.google.com:19302"}
}

type discovery struct {
	manager *quicreuse.ConnManager
	mu      sync.Mutex
	mapped  []ma.Multiaddr
}

// 复用 libp2p 管理的监听端口，独立 UDP 套接字的映射不能用于 QUIC 打洞。
func (d *discovery) transport(key ic.PrivKey, manager *quicreuse.ConnManager, psk pnet.PSK, gate connmgr.ConnectionGater, resources network.ResourceManager) (transport.Transport, error) {
	d.manager = manager
	return quic.NewTransport(key, manager, psk, gate, resources)
}

func (d *discovery) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.mapped)
}

func (d *discovery) start(ctx context.Context, h host.Host, servers []string) func() {
	if len(servers) == 0 {
		return func() {}
	}
	for _, addr := range h.Network().ListenAddresses() {
		local, _, err := quicreuse.FromQuicMultiaddr(addr)
		if err != nil || local.IP.To4() == nil {
			continue
		}
		conn, err := d.manager.SharedNonQUICPacketConn("udp4", local)
		if err != nil {
			logging.Debug("dcutr: STUN socket unavailable", "err", err)
			continue
		}
		return d.gather(ctx, conn, servers)
	}
	return func() {}
}

type transaction struct {
	id   [stun.TransactionIDSize]byte
	from netip.AddrPort
}

func (d *discovery) gather(parent context.Context, conn net.PacketConn, servers []string) func() {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	var pending sync.Map
	var wg sync.WaitGroup
	wg.Add(len(servers) + 1)
	stopWatch := routine.OnCancel(ctx, "dcutr.stun.close", func() { _ = conn.Close() })
	routine.Go("dcutr.stun.read", func() {
		defer wg.Done()
		defer cancel()
		buf := make([]byte, 1500)
		for ctx.Err() == nil {
			n, from, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			src, ok := from.(*net.UDPAddr)
			if !ok {
				continue
			}
			mapped, ok := binding(buf[:n], src.AddrPort(), &pending)
			if ok {
				d.mu.Lock()
				d.mapped = ma.Unique(append(d.mapped, mapped))
				d.mu.Unlock()
			}
		}
	})
	for _, server := range servers {
		routine.Go("dcutr.stun.query", func() {
			defer wg.Done()
			query(ctx, conn, strings.TrimSpace(server), &pending)
		})
	}
	return func() {
		cancel()
		stopWatch()
		wg.Wait()
	}
}

func query(ctx context.Context, conn net.PacketConn, server string, pending *sync.Map) {
	host, service, err := net.SplitHostPort(server)
	if err != nil || host == "" {
		return
	}
	port, err := strconv.ParseUint(service, 10, 16)
	if err != nil || port == 0 {
		return
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
	if err != nil || len(ips) == 0 || ctx.Err() != nil {
		return
	}
	dst := netip.AddrPortFrom(ips[0].Unmap(), uint16(port))
	request, err := stun.Build(stun.TransactionID, stun.BindingRequest, stun.Fingerprint)
	if err != nil {
		return
	}
	key := transaction{request.TransactionID, dst}
	pending.Store(key, struct{}{})
	if _, err := conn.WriteTo(request.Raw, net.UDPAddrFromAddrPort(dst)); err != nil {
		return
	}
	select {
	case <-ctx.Done():
	case <-time.After(500 * time.Millisecond):
		if _, outstanding := pending.Load(key); outstanding {
			_, _ = conn.WriteTo(request.Raw, net.UDPAddrFromAddrPort(dst))
		}
	}
}

func binding(raw []byte, src netip.AddrPort, pending *sync.Map) (ma.Multiaddr, bool) {
	var msg stun.Message
	if !stun.IsMessage(raw) || stun.Decode(raw, &msg) != nil || msg.Type != stun.BindingSuccess {
		return nil, false
	}
	src = netip.AddrPortFrom(src.Addr().Unmap(), src.Port())
	key := transaction{msg.TransactionID, src}
	if _, ok := pending.Load(key); !ok || msg.Contains(stun.AttrFingerprint) && stun.Fingerprint.Check(&msg) != nil {
		return nil, false
	}
	var addr stun.XORMappedAddress
	if addr.GetFrom(&msg) != nil || addr.IP.To4() == nil || addr.Port == 0 {
		return nil, false
	}
	a, err := ma.NewMultiaddr("/ip4/" + addr.IP.String() + "/udp/" + strconv.Itoa(addr.Port) + "/quic-v1")
	if err != nil || !manet.IsPublicAddr(a) {
		return nil, false
	}
	pending.Delete(key)
	return a, true
}
