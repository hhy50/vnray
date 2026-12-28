package user

import (
	"context"
	"crypto/tls"
	"encoding/hex"
	"io"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"
)

func TestLive(t *testing.T) {
	server := os.Getenv("VNRAY_TEST_SERVER")
	if server == "" {
		t.Skip("set VNRAY_TEST_SERVER and pipe user key on stdin")
	}
	b, e := io.ReadAll(os.Stdin)
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var s Service
	ready := make(chan error, 2)
	go s.Run(ctx, server, strings.TrimSpace(string(b)), func(e error) {
		select {
		case ready <- e:
		default:
		}
	})
	select {
	case e := <-ready:
		if e != nil {
			t.Fatal(e)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	t.Run("udp", func(t *testing.T) {
		p, e := s.UDP(ctx, netip.MustParseAddrPort("223.5.5.5:53"))
		if e != nil {
			t.Fatal(e)
		}
		defer p.Close()
		q, _ := hex.DecodeString("456701000001000000000000076578616d706c6503636f6d0000010001")
		for i := byte(1); i <= 3; i++ {
			q[1] = i
			if e = p.WritePacket(q); e != nil {
				t.Fatal(e)
			}
			r, e := p.ReadPacket()
			if e != nil || len(r) < 12 || r[0] != q[0] || r[1] != i || r[2]&128 == 0 {
				t.Fatalf("DNS response length %d error %v", len(r), e)
			}
		}
	})
	t.Run("tcp", func(t *testing.T) {
		c, e := s.TCP(ctx, netip.MustParseAddrPort("223.5.5.5:443"))
		if e != nil {
			t.Fatal(e)
		}
		defer c.Close()
		if e = tls.Client(c, &tls.Config{ServerName: "dns.alidns.com"}).HandshakeContext(ctx); e != nil {
			t.Fatal(e)
		}
	})
}
