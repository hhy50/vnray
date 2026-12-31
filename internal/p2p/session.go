package p2p

import (
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"

	"github.com/hhy50/vnray/internal/tcp"
)

const nativeStreamsVersion byte = 2

type quicSession struct {
	link           *libLink
	conn           *quic.Conn
	acceptDeadline atomic.Value
}

type quicStream struct {
	*quic.Stream
	conn *quic.Conn
}

// 首流只确认传输版本，业务从下一条双向流开始。
func (s *quicSession) confirm(ctx context.Context, accept bool) error {
	var stream *quic.Stream
	var err error
	if accept {
		stream, err = s.accept(ctx)
	} else {
		stream, err = s.conn.OpenStreamSync(ctx)
	}
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = stream.SetDeadline(time.Now()) })
	defer stop()
	send := func() error {
		if _, err := stream.Write([]byte{nativeStreamsVersion}); err != nil {
			return err
		}
		return stream.Close()
	}
	if !accept {
		if err := send(); err != nil {
			return err
		}
	}
	var version [1]byte
	if _, err := io.ReadFull(stream, version[:]); err != nil {
		return err
	}
	if version[0] != nativeStreamsVersion {
		return errors.New("p2p: incompatible QUIC stream version")
	}
	if n, err := stream.Read(version[:]); n != 0 || err != io.EOF {
		return errors.New("p2p: expected end of confirmation stream")
	}
	if accept {
		return send()
	}
	return nil
}

func (s *quicSession) OpenStream() (tcp.Stream, error) {
	return s.OpenStreamContext(context.Background())
}

func (s *quicSession) OpenStreamContext(ctx context.Context) (tcp.Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stream, err := s.conn.OpenStreamSync(ctx)
	if err != nil {
		return nil, err
	}
	return &quicStream{Stream: stream, conn: s.conn}, nil
}

func (s *quicSession) accept(ctx context.Context) (*quic.Stream, error) {
	stream, err := s.conn.AcceptStream(ctx)
	if err != nil {
		return nil, err
	}
	// libp2p 启用了 RequireStreamCreditRelease，双向结束后才能归还名额。
	stream.ReleaseStreamCredit()
	return stream, nil
}

func (s *quicSession) AcceptStream() (tcp.Stream, error) {
	ctx := context.Background()
	if d, ok := s.acceptDeadline.Load().(time.Time); ok && !d.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, d)
		defer cancel()
	}
	stream, err := s.accept(ctx)
	if err != nil {
		return nil, err
	}
	return &quicStream{Stream: stream, conn: s.conn}, nil
}

func (s *quicSession) SetDeadline(t time.Time) error {
	s.acceptDeadline.Store(t)
	return nil
}

func (s *quicSession) CloseChan() <-chan struct{} { return s.conn.Context().Done() }
func (s *quicSession) IsClosed() bool             { return s.conn.Context().Err() != nil }
func (s *quicSession) Close() error               { return s.link.Close() }
func (s *quicSession) RemoteAddr() net.Addr       { return s.conn.RemoteAddr() }

func (s *quicStream) ID() uint32           { return uint32(s.StreamID()) }
func (s *quicStream) LocalAddr() net.Addr  { return s.conn.LocalAddr() }
func (s *quicStream) RemoteAddr() net.Addr { return s.conn.RemoteAddr() }
func (s *quicStream) CloseRead() error {
	s.CancelRead(0)
	return nil
}

// Abort 在代理收尾时解除阻塞，保留已经写入的 FIN 和数据。
func (s *quicStream) Abort() {
	s.CancelRead(0)
	_ = s.SetWriteDeadline(time.Now())
	_ = s.Close()
}
