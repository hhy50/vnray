package client

import (
	"net"
	"testing"

	"github.com/hhy50/vnray/internal/dispatch"
)

func TestWrapAuthorizedTCP(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	addr := ln.Addr().(*net.TCPAddr)
	target := dispatch.Destination{Host: "127.0.0.1", Port: addr.Port}
	var wrapped net.Conn
	d := embeddedDispatcher{wrap: func(c net.Conn) net.Conn {
		wrapped = c
		return c
	}}
	if c, err := d.DialTCP(t.Context(), target); err == nil || c != nil || wrapped != nil {
		t.Fatal("unapproved TCP socket reached wrapper")
	}
	d.allow = func(h string, p int) bool { return h == target.Host && p == target.Port }
	c, err := d.DialTCP(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c != wrapped || c.RemoteAddr().String() != addr.String() {
		t.Fatal("wrapper did not receive the authorized connection")
	}
}
