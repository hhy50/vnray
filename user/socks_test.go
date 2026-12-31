package user

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/hhy50/vnray/internal/protocol"
)

type testForwarder struct {
	done <-chan struct{}
	dest chan protocol.Address
	conn net.Conn
}

func (f testForwarder) Done() <-chan struct{} { return f.done }

func (f testForwarder) ForwardContext(_ context.Context, dest protocol.Address) (net.Conn, error) {
	f.dest <- dest
	if f.conn == nil {
		return nil, errors.New("rejected")
	}
	return f.conn, nil
}

func TestForward(t *testing.T) {
	for _, tc := range []struct {
		name string
		addr []byte
		host string
	}{
		{"domain", append([]byte{3, 8}, []byte("host.lan")...), "host.lan"},
		{"ipv4", []byte{1, 10, 0, 0, 1}, "10.0.0.1"},
		{"ipv6", append([]byte{4}, net.IPv6loopback...), "::1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local, app := net.Pipe()
			defer app.Close()
			peer, target := net.Pipe()
			defer target.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			deadline, _ := ctx.Deadline()
			_ = app.SetDeadline(deadline)
			_ = target.SetDeadline(deadline)
			f := testForwarder{dest: make(chan protocol.Address, 1), conn: peer}
			defer peer.Close()
			want := protocol.Address{Host: tc.host, Port: 443}
			done := make(chan error, 1)
			go func() {
				defer local.Close()
				done <- forward(ctx, local, f)
			}()
			mustWriteRead(t, app, []byte{5, 2, 2, 0}, []byte{5, 0})
			request := append([]byte{5, 1, 0}, tc.addr...)
			mustWriteRead(t, app, append(request, 1, 187), []byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
			select {
			case dest := <-f.dest:
				if dest != want {
					t.Fatalf("destination %+v, want %+v", dest, want)
				}
			case <-ctx.Done():
				t.Fatal("no forward")
			}
			go func() { _, _ = io.Copy(target, target) }()
			mustWriteRead(t, app, []byte("hello"), []byte("hello"))
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("cancel did not stop transfer")
			}
		})
	}
}

func mustWriteRead(t *testing.T, conn net.Conn, send, want []byte) {
	t.Helper()
	if _, err := conn.Write(send); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(want))
	if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("got %x, want %x: %v", got, want, err)
	}
}

func TestSOCKSRejectAndCancel(t *testing.T) {
	for _, tc := range []struct {
		name    string
		request []byte
		status  byte
	}{
		{"unsupported method", nil, 255},
		{"bind", []byte{5, 2, 0, 1}, 7},
		{"unsupported address", []byte{5, 1, 0, 9}, 8},
		{"zero port", []byte{5, 1, 0, 1, 127, 0, 0, 1, 0, 0}, 1},
		{"reject", []byte{5, 1, 0, 1, 127, 0, 0, 1, 0, 80}, 5},
		{"cancel", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local, app := net.Pipe()
			defer app.Close()
			_ = app.SetDeadline(time.Now().Add(3 * time.Second))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				defer local.Close()
				done <- forward(ctx, local, testForwarder{dest: make(chan protocol.Address, 1)})
			}()
			switch tc.status {
			case 255:
				mustWriteRead(t, app, []byte{5, 1, 2}, []byte{5, 255})
			case 0:
				mustWriteRead(t, app, []byte{5, 1, 0}, []byte{5, 0})
				cancel()
			default:
				mustWriteRead(t, app, []byte{5, 1, 0}, []byte{5, 0})
				mustWriteRead(t, app, tc.request, []byte{5, tc.status, 0, 1, 0, 0, 0, 0, 0, 0})
			}
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("unexpected success")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("handshake did not stop")
			}
		})
	}
}

func TestSOCKSSessionShutdown(t *testing.T) {
	for _, reason := range []string{"disconnect", "cancel"} {
		t.Run(reason, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			disconnected := make(chan struct{})
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				serve(ctx, ln, testForwarder{done: disconnected})
			}()
			app, err := net.DialTimeout("tcp", ln.Addr().String(), 3*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer app.Close()
			_ = app.SetDeadline(time.Now().Add(3 * time.Second))
			mustWriteRead(t, app, []byte{5, 1, 0}, []byte{5, 0})
			if reason == "disconnect" {
				close(disconnected)
			} else {
				cancel()
			}
			select {
			case <-stopped:
			case <-time.After(3 * time.Second):
				t.Fatal("listener did not drain pending handshake")
			}
			var buf [1]byte
			if _, err := app.Read(buf[:]); !errors.Is(err, io.EOF) {
				t.Fatalf("expected EOF, got %v", err)
			}
		})
	}
}
