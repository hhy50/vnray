package transport

import (
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/hhy50/vnray/internal/protocol"
)

type panicPumpEndpoint struct {
	done chan struct{}
	once sync.Once
}

func (p *panicPumpEndpoint) Read([]byte) (int, error)    { panic("downstream read") }
func (p *panicPumpEndpoint) Write(b []byte) (int, error) { return len(b), nil }
func (p *panicPumpEndpoint) Close() error {
	p.once.Do(func() { close(p.done) })
	return nil
}

func TestInlinePumpPanicClosesBothEndpoints(t *testing.T) {
	for _, udp := range []bool{false, true} {
		name := "tcp"
		if udp {
			name = "udp"
		}
		t.Run(name, func(t *testing.T) {
			a, peer := net.Pipe()
			defer a.Close()
			defer peer.Close()
			b := &panicPumpEndpoint{done: make(chan struct{})}
			done := make(chan any, 1)
			go func() {
				defer func() { done <- recover() }()
				if udp {
					ProxyDatagramBidirectional(protocol.NewDatagramConn(a), protocol.NewDatagramConn(b), "test.inline.panic.udp", time.Second)
				} else {
					ProxyBidirectional(a, b, "test.inline.panic.tcp")
				}
			}()
			select {
			case recovered := <-done:
				if recovered != "downstream read" {
					t.Fatalf("recovered = %v, want downstream read", recovered)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("panic left another pump blocked")
			}
			select {
			case <-b.done:
			default:
				t.Fatal("downstream endpoint was not closed")
			}
			_ = peer.SetReadDeadline(time.Now().Add(time.Second))
			if _, err := peer.Read(make([]byte, 1)); err != io.EOF {
				t.Fatalf("upstream peer read = %v, want EOF", err)
			}
		})
	}
}
