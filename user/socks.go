package user

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/hhy50/vnray/internal/logging"
	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/routine"
)

const socksTimeout = 10 * time.Second

func listenAndServe(ctx context.Context, listen string, peer socksPeer) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", listen)
	if err != nil {
		return fmt.Errorf("listen %s: %w", listen, err)
	}
	logging.Info("user: encrypted p2p session established", "listen", ln.Addr())
	serve(ctx, ln, peer)
	return nil
}

func serve(ctx context.Context, ln net.Listener, peer socksPeer) {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	routine.Go("user.listener.cancel", func() {
		defer wg.Done()
		select {
		case <-ctx.Done():
		case <-peer.Done():
		}
		cancel()
		_ = ln.Close()
	})
	defer func() { cancel(); wg.Wait() }()
	for {
		local, err := ln.Accept()
		if err != nil {
			if ctx.Err() == nil {
				logging.Warn("user: accept failed", "err", err)
			}
			return
		}
		wg.Add(1)
		routine.Go("user.listener.forward", func() {
			defer wg.Done()
			defer local.Close()
			if err := forward(ctx, local, peer); err != nil && ctx.Err() == nil {
				logging.Warn("user: forward failed", "err", err)
			}
		})
	}
}

type socksPeer interface {
	Done() <-chan struct{}
	ForwardContext(context.Context, protocol.Address) (net.Conn, error)
}

func forward(ctx context.Context, local net.Conn, peer socksPeer) error {
	dest, err := socksRequest(ctx, local)
	if err != nil {
		return err
	}
	stream, err := peer.ForwardContext(ctx, dest)
	if err != nil {
		_ = socksReply(local, 5)
		return err
	}
	defer stream.Close()
	if err := socksReply(local, 0); err != nil {
		return err
	}
	if err := local.SetDeadline(time.Time{}); err != nil {
		return err
	}
	Relay(ctx, local, stream)
	return nil
}

func socksReply(conn net.Conn, status byte) error {
	_, err := conn.Write([]byte{5, status, 0, 1, 0, 0, 0, 0, 0, 0})
	return err
}

func socksRequest(ctx context.Context, conn net.Conn) (protocol.Address, error) {
	var dest protocol.Address
	if err := conn.SetDeadline(time.Now().Add(socksTimeout)); err != nil {
		return dest, err
	}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		routine.Go("user.socks.cancel", func() {
			defer close(done)
			_ = conn.Close()
		})
	})
	defer func() {
		if !stop() {
			<-done
		}
	}()
	var header [4]byte
	if _, err := io.ReadFull(conn, header[:2]); err != nil {
		return dest, err
	}
	if header[0] != 5 {
		return dest, errors.New("expected SOCKS5")
	}
	methods := make([]byte, header[1])
	if _, err := io.ReadFull(conn, methods); err != nil {
		return dest, err
	}
	if bytes.IndexByte(methods, 0) < 0 {
		_, _ = conn.Write([]byte{5, 255})
		return dest, errors.New("SOCKS5 no compatible method")
	}
	if _, err := conn.Write([]byte{5, 0}); err != nil {
		return dest, err
	}
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return dest, err
	}
	if header[0] != 5 || header[1] != 1 || header[2] != 0 {
		_ = socksReply(conn, 7)
		return dest, errors.New("expected SOCKS5 CONNECT")
	}
	switch header[3] {
	case 1, 4:
		size := net.IPv4len
		if header[3] == 4 {
			size = net.IPv6len
		}
		ip := make(net.IP, size)
		if _, err := io.ReadFull(conn, ip); err != nil {
			return dest, err
		}
		dest.Host = ip.String()
	case 3:
		if _, err := io.ReadFull(conn, header[:1]); err != nil {
			return dest, err
		}
		host := make([]byte, header[0])
		if _, err := io.ReadFull(conn, host); err != nil {
			return dest, err
		}
		dest.Host = string(host)
	default:
		_ = socksReply(conn, 8)
		return dest, errors.New("unsupported SOCKS5 address type")
	}
	if _, err := io.ReadFull(conn, header[:2]); err != nil {
		return dest, err
	}
	dest.Port = binary.BigEndian.Uint16(header[:2])
	if dest.Host == "" || dest.Port == 0 {
		_ = socksReply(conn, 1)
		return dest, errors.New("empty SOCKS5 destination")
	}
	return dest, nil
}
