package netlimit

import (
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"testing/synctest"
)

func TestListenerCloseUnblocksAccept(t *testing.T) {
	for _, state := range []string{"saturated", "accepting", "closed"} {
		t.Run(state, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				raw := newTestListener()
				ln := New(raw, 1).(*Listener)
				t.Cleanup(func() { _ = ln.Close() })
				var active net.Conn
				if state == "saturated" {
					server, client := net.Pipe()
					t.Cleanup(func() { _ = client.Close() })
					raw.results <- acceptResult{conn: server}
					var err error
					active, err = ln.Accept()
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = active.Close() })
				}
				if state == "closed" {
					_ = ln.Close()
				}

				const waiters = 8
				errs := make(chan error, waiters)
				for range waiters {
					go func() {
						conn, err := ln.Accept()
						if conn != nil {
							_ = conn.Close()
						}
						errs <- err
					}()
				}
				synctest.Wait()
				wantCalls := 1
				if state == "closed" {
					wantCalls = 0
				}
				if raw.calls != wantCalls {
					t.Fatalf("underlying Accept calls = %d, want %d", raw.calls, wantCalls)
				}
				_ = ln.Close()
				for range waiters {
					if err := <-errs; !errors.Is(err, net.ErrClosed) {
						t.Fatalf("Accept error = %v, want net.ErrClosed", err)
					}
				}
				wantPermits := 0
				if active != nil {
					wantPermits = 1
				}
				if got := len(ln.sem); got != wantPermits {
					t.Fatalf("held permits = %d, want %d", got, wantPermits)
				}
			})
		})
	}
}

func TestListenerClosePreservesActiveConn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		raw := newTestListener()
		ln := New(raw, 1).(*Listener)
		t.Cleanup(func() { _ = ln.Close() })
		server, client := net.Pipe()
		defer client.Close()
		raw.results <- acceptResult{conn: server}
		conn, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = ln.Close()
		written := make(chan error, 1)
		go func() {
			_, err := client.Write([]byte("ok"))
			written <- err
		}()
		buf := make([]byte, 2)
		if _, err := io.ReadFull(conn, buf); err != nil {
			t.Fatal(err)
		}
		if err := <-written; err != nil {
			t.Fatal(err)
		}
		if string(buf) != "ok" {
			t.Fatalf("read %q, want ok", buf)
		}
		var closes sync.WaitGroup
		for range 8 {
			closes.Go(func() { _ = conn.Close() })
		}
		closes.Wait()
		if got := len(ln.sem); got != 0 {
			t.Fatalf("held permits after connection close = %d, want 0", got)
		}
	})
}

func TestListenerAcceptErrorReleasesPermit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		raw := newTestListener()
		ln := New(raw, 1).(*Listener)
		defer ln.Close()
		wantErr := errors.New("accept failed")
		raw.results <- acceptResult{err: wantErr}
		if _, err := ln.Accept(); !errors.Is(err, wantErr) {
			t.Fatalf("Accept error = %v, want %v", err, wantErr)
		}
		if got := len(ln.sem); got != 0 {
			t.Fatalf("held permits after accept error = %d, want 0", got)
		}
		server, client := net.Pipe()
		defer client.Close()
		raw.results <- acceptResult{conn: server}
		conn, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
	})
}

func TestListenerCloseDuringAccept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		raw := newTestListener()
		ln := New(raw, 1).(*Listener)
		defer ln.Close()
		server, client := net.Pipe()
		defer client.Close()
		raw.results <- acceptResult{conn: server, beforeReturn: func() { _ = ln.Close() }}
		conn, err := ln.Accept()
		if conn != nil {
			_ = conn.Close()
			t.Fatal("Accept returned a connection after Close")
		}
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Accept error = %v, want net.ErrClosed", err)
		}
		if _, err := client.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Fatalf("peer read error = %v, want EOF", err)
		}
		if got := len(ln.sem); got != 0 {
			t.Fatalf("held permits = %d, want 0", got)
		}
	})
}

type acceptResult struct {
	conn         net.Conn
	err          error
	beforeReturn func()
}

type testListener struct {
	results chan acceptResult
	closed  chan struct{}
	once    sync.Once
	calls   int
}

func newTestListener() *testListener {
	return &testListener{results: make(chan acceptResult, 1), closed: make(chan struct{})}
}

func (l *testListener) Accept() (net.Conn, error) {
	l.calls++
	select {
	case result := <-l.results:
		if result.beforeReturn != nil {
			result.beforeReturn()
		}
		return result.conn, result.err
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *testListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *testListener) Addr() net.Addr {
	return &net.TCPAddr{}
}
