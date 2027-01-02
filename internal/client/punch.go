package client

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/hhy50/vnray/internal/dcutr"
	"github.com/hhy50/vnray/internal/dispatch"
	"github.com/hhy50/vnray/internal/logging"
	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/routine"
	"github.com/hhy50/vnray/internal/rule"
	"github.com/hhy50/vnray/internal/tcp"
)

func (c *Client) handlePunch(ctx context.Context, signal tcp.Stream, first *protocol.Frame) error {
	handshake, finish := context.WithTimeout(ctx, dcutr.Timeout)
	defer finish()
	deadline, _ := handshake.Deadline()
	if err := signal.SetDeadline(deadline); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	offer, err := protocol.ParsePunch(first)
	if err != nil {
		return err
	}
	policy, err := rule.Compile(rule.NameDefault, rule.Rule{Reject: offer.Reject, Direct: offer.Direct})
	if err != nil {
		return err
	}
	peer, err := dcutr.Accept(handshake, signal, offer)
	if err != nil {
		return err
	}
	finish()
	stopPeer := watchCancellation(ctx, func() { _ = peer.Close() })
	defer stopPeer()
	logging.Info("client: encrypted p2p session established", "remote", peer.RemoteAddr())
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		_ = peer.Close()
		wg.Wait()
	}()
	for {
		stream, err := peer.AcceptStream()
		if err != nil {
			if peer.IsClosed() || errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		wg.Add(1)
		routine.Go("client.p2p.forward", func() {
			defer wg.Done()
			c.peerForward(ctx, stream, policy)
		})
	}
}

// 用户流不能复用服务端控制流的分派入口，尤其不能接收 PortMap 和 ConfigPush。
func (c *Client) peerForward(ctx context.Context, stream tcp.Stream, policy *rule.Compiled) {
	if reader, ok := stream.(interface{ CloseRead() error }); ok {
		defer reader.CloseRead()
	}
	defer stream.Close()
	if err := stream.SetDeadline(time.Now().Add(AuthTimeout)); err != nil {
		return
	}
	frame, err := protocol.NewDecoder(stream).ReadFrame()
	if err != nil || frame.Type != protocol.Forward || frame.Flags & ^protocol.FlagUDP != 0 {
		return
	}
	addr, err := protocol.ReadAddress(frame.Body)
	if err != nil || frame.PayloadLen != uint32(len(addr.Host)+3) || frame.CloseBody() != nil {
		return
	}
	dest := dispatch.Destination{Host: addr.Host, Port: int(addr.Port)}
	if frame.Flags == protocol.FlagUDP {
		dest.Network = "udp"
	}
	verdict := policy.Verdict(dest.Host)
	if !dest.IsValid() || verdict == rule.Reject {
		protocol.WriteReply(stream, protocol.ForwardResult, protocol.Reply{Reason: "destination rejected"})
		return
	}
	dispatcher := c.dispatcher
	if verdict == rule.Direct && c.direct != nil {
		dispatcher = c.direct
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	outbound, err := openOutbound(ctx, dispatcher, dest)
	if err != nil {
		protocol.WriteReply(stream, protocol.ForwardResult, protocol.Reply{Reason: errorReason(err)})
		return
	}
	defer outbound.Close()
	reply, err := protocol.NewReplyFrame(protocol.ForwardResult, protocol.Reply{OK: true})
	if err != nil || protocol.NewEncoder(stream).WriteFrame(reply) != nil || stream.SetDeadline(time.Time{}) != nil {
		return
	}
	relayStream(ctx, stream, outbound, dest.Network == "udp")
}
