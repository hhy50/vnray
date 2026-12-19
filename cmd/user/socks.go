package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"time"

	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/routine"
)

const socksTimeout = 10 * time.Second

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
