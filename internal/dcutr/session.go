package dcutr

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/multiformats/go-multistream"

	"github.com/hhy50/vnray/internal/tcp"
)

type nativeSession struct {
	conn     network.Conn
	incoming chan network.Stream
	done     chan struct{}
	once     sync.Once
	deadline atomic.Value
	next     atomic.Uint32
}

func newSession(ctx context.Context, h host.Host, anchor network.Stream, accept bool) (*nativeSession, error) {
	s := &nativeSession{conn: anchor.Conn(), done: make(chan struct{})}
	if deadline, ok := ctx.Deadline(); ok {
		if err := anchor.SetDeadline(deadline); err != nil {
			return nil, err
		}
	}
	stop := context.AfterFunc(ctx, func() { _ = anchor.Reset() })
	defer stop()
	// 拨号端收到确认后才可开业务流，避免首流与处理器注册竞态。
	ready := [1]byte{1}
	if accept {
		s.incoming = make(chan network.Stream, 64)
		h.SetStreamHandler(forwardProtocol, s.receive)
		if _, err := anchor.Write(ready[:]); err != nil {
			return nil, err
		}
	} else {
		if _, err := io.ReadFull(anchor, ready[:]); err != nil {
			return nil, err
		}
		if ready[0] != 1 {
			return nil, errors.New("dcutr: invalid session confirmation")
		}
	}
	if !stop() {
		return nil, ctx.Err()
	}
	return s, anchor.SetDeadline(time.Time{})
}

func (s *nativeSession) receive(stream network.Stream) {
	if !s.IsClosed() && stream.Conn().ID() == s.conn.ID() && directConnection(stream.Conn(), s.conn.RemotePeer()) {
		select {
		case s.incoming <- stream:
			return
		default:
		}
	}
	_ = stream.Reset()
}

func (s *nativeSession) RemoteAddr() net.Addr       { return address(s.conn.RemoteMultiaddr()) }
func (s *nativeSession) CloseChan() <-chan struct{} { return s.done }
func (s *nativeSession) IsClosed() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (s *nativeSession) Close() error {
	s.once.Do(func() {
		close(s.done)
		// 每次配对独占直连。先中断在途读写，不能用 FIN 等待已失联对端继续消费。
		for _, stream := range s.conn.GetStreams() {
			_ = stream.SetDeadline(time.Now())
			_ = stream.Reset()
		}
		_ = s.conn.Close()
	})
	return nil
}

func (s *nativeSession) SetDeadline(t time.Time) error {
	s.deadline.Store(t)
	return nil
}

func (s *nativeSession) AcceptStream() (tcp.Stream, error) {
	var timeout <-chan time.Time
	if deadline, ok := s.deadline.Load().(time.Time); ok && !deadline.IsZero() {
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		timeout = timer.C
	}
	select {
	case <-s.done:
		return nil, net.ErrClosed
	case <-timeout:
		return nil, context.DeadlineExceeded
	case stream := <-s.incoming:
		return s.wrap(stream)
	}
}

func (s *nativeSession) OpenStream() (tcp.Stream, error) {
	return s.OpenStreamContext(context.Background())
}

func (s *nativeSession) OpenStreamContext(ctx context.Context) (tcp.Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.IsClosed() {
		return nil, net.ErrClosed
	}
	if s.incoming != nil {
		return nil, errors.ErrUnsupported
	}
	// 固定在已验证的直连上，禁止重新选择路由或回落到中转。
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	stream, err := s.conn.NewStream(ctx)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = stream.Reset() })
	err = multistream.SelectProtoOrFail(forwardProtocol, stream)
	if !stop() {
		return nil, ctx.Err()
	}
	if err == nil {
		err = stream.SetProtocol(forwardProtocol)
	}
	if err != nil {
		_ = stream.Reset()
		return nil, err
	}
	return s.wrap(stream)
}

func (s *nativeSession) wrap(stream network.Stream) (tcp.Stream, error) {
	if s.IsClosed() {
		_ = stream.Reset()
		return nil, net.ErrClosed
	}
	return &nativeStream{Stream: stream, id: s.next.Add(1)}, nil
}

type nativeStream struct {
	network.Stream
	id        uint32
	writeMu   sync.Mutex
	readDone  atomic.Bool
	writeDone atomic.Bool
	release   sync.Once
}

func (s *nativeStream) ID() uint32           { return s.id }
func (s *nativeStream) LocalAddr() net.Addr  { return address(s.Conn().LocalMultiaddr()) }
func (s *nativeStream) RemoteAddr() net.Addr { return address(s.Conn().RemoteMultiaddr()) }

func (s *nativeStream) Read(p []byte) (int, error) {
	n, err := s.Stream.Read(p)
	if errors.Is(err, io.EOF) || errors.Is(err, network.ErrReset) {
		s.readDone.Store(true)
		s.finish()
	}
	return n, err
}

func (s *nativeStream) Write(p []byte) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.writeDone.Load() {
		return 0, net.ErrClosed
	}
	return s.Stream.Write(p)
}

// tcp.Stream.Close 只发送 FIN，调用者还要读取响应。
func (s *nativeStream) Close() error { return s.CloseWrite() }

func (s *nativeStream) Abort() {
	_ = s.SetDeadline(time.Now())
	_ = s.CloseRead()
	_ = s.CloseWrite()
}

func (s *nativeStream) CloseWrite() error {
	if !s.writeMu.TryLock() {
		_ = s.Stream.SetWriteDeadline(time.Now())
		s.writeMu.Lock()
	}
	defer s.writeMu.Unlock()
	if s.writeDone.Load() {
		return nil
	}
	err := s.Stream.CloseWrite()
	s.writeDone.Store(true)
	s.finish()
	return err
}

func (s *nativeStream) CloseRead() error {
	if s.readDone.Swap(true) {
		return nil
	}
	err := s.Stream.CloseRead()
	s.finish()
	return err
}

func (s *nativeStream) finish() {
	if s.readDone.Load() && s.writeDone.Load() {
		s.release.Do(func() { _ = s.Stream.Close() })
	}
}
