// Package userclient 连接 vnray-user 并提供中转和 P2P 转发会话。
package userclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/hhy50/vnray/internal/authkey"
	"github.com/hhy50/vnray/internal/dcutr"
	"github.com/hhy50/vnray/internal/logging"
	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/routine"
	"github.com/hhy50/vnray/internal/secure"
	"github.com/hhy50/vnray/internal/tcp"
)

// DialTimeout 是拨号及单次请求握手的超时。
const DialTimeout = 5 * time.Second

// AuthError 表示 UserAuth 被拒绝。
type AuthError struct {
	Reply protocol.Reply
}

func (e *AuthError) Error() string {
	return fmt.Sprintf("user auth rejected: %s", e.Reply.Reason)
}

// Client 是一条已认证的用户多路复用会话。
type Client struct {
	session tcp.Session
	control tcp.Session
}

// Dial 以兼容模式连接 vnray-user 独立端口，经服务端转发。
func Dial(addr string, req protocol.UserAuthRequest, cfg *tcp.SessionConfig, muxer tcp.Muxer) (*Client, error) {
	conn, err := net.DialTimeout("tcp", addr, DialTimeout)
	if err != nil {
		return nil, fmt.Errorf("userclient: dial %s: %w", addr, err)
	}
	if muxer == nil {
		muxer = tcp.DefaultMuxer()
	}
	if cfg == nil {
		cfg = tcp.DefaultSessionConfig()
	}
	return authenticate(context.Background(), conn, req, cfg, muxer)
}

// DialDirect 经加密控制连接申请打洞，返回与绑定客户端建立的多路复用会话。
func DialDirect(ctx context.Context, addr string, req protocol.UserAuthRequest) (_ *Client, resultErr error) {
	started := time.Now()
	phase := "rendezvous"
	defer func() {
		if resultErr != nil {
			logging.Warn("direct: connection failed", "phase", phase, "elapsed", time.Since(started), "error_type", fmt.Sprintf("%T", resultErr), "timeout", errors.Is(resultErr, context.DeadlineExceeded))
		}
	}()
	if req.Key == "" {
		return nil, errors.New("userclient: missing user key")
	}
	dialer := net.Dialer{Timeout: DialTimeout}
	raw, err := dialer.DialContext(ctx, "tcp4", addr)
	if err != nil {
		return nil, err
	}
	phase = "secure"
	conn, err := secure.Client(ctx, raw, authkey.UserKey(req.Key))
	if err != nil {
		return nil, err
	}
	if !conn.Encrypted() {
		_ = conn.Close()
		return nil, errors.New("userclient: encrypted control required")
	}
	phase = "authorize"
	control, err := authenticate(ctx, conn, req, tcp.DefaultSessionConfig(), tcp.YamuxMuxer())
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, dcutr.Timeout)
	defer cancel()
	ready := false
	defer func() {
		if !ready {
			_ = control.Close()
		}
	}()
	phase = "signal"
	signal, err := tcp.OpenStreamContext(ctx, control.session)
	if err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	if err := signal.SetDeadline(deadline); err != nil {
		return nil, err
	}
	stop := cancelStream(ctx, signal)
	phase = "dcutr"
	peer, err := dcutr.Dial(ctx, signal)
	stop()
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		_ = peer.Close()
		return nil, err
	}
	c := &Client{session: peer, control: control.session}
	ready = true
	return c, nil
}

func authenticate(ctx context.Context, conn net.Conn, req protocol.UserAuthRequest, cfg *tcp.SessionConfig, muxer tcp.Muxer) (*Client, error) {
	session, err := muxer.Client(conn, cfg)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("userclient: %s client: %w", muxer.Name(), err)
	}
	c := &Client{session: session}
	frame, err := protocol.NewUserAuthFrame(req)
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	auth, err := c.request(ctx, frame, protocol.AuthResult)
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	_ = auth.Close()
	return c, nil
}

// Forward 打开到 dest 的 TCP 转发流。
func (c *Client) Forward(dest protocol.Address) (net.Conn, error) {
	return c.ForwardContext(context.Background(), dest)
}

// ForwardContext 在握手阶段支持取消，成功后的流由调用者关闭。
func (c *Client) ForwardContext(ctx context.Context, dest protocol.Address) (net.Conn, error) {
	frame, err := protocol.NewForwardFrame(dest)
	if err != nil {
		return nil, err
	}
	return c.request(ctx, frame, protocol.ForwardResult)
}

// ForwardUDP opens a framed datagram stream on a direct session.
func (c *Client) ForwardUDP(ctx context.Context, dest protocol.Address) (protocol.DatagramConn, error) {
	if c.control == nil {
		return nil, errors.New("UDP requires P2P")
	}
	frame, err := protocol.NewForwardFrame(dest)
	if err != nil {
		return nil, err
	}
	frame.Flags = protocol.FlagUDP
	stream, err := c.request(ctx, frame, protocol.ForwardResult)
	if err != nil {
		return nil, err
	}
	return protocol.NewDatagramConn(packetStream{stream}), nil
}

type packetStream struct{ tcp.Stream }

func (p packetStream) Close() error {
	return discardStream(p.Stream)
}

// 不再读取响应时显式释放读端，否则原生流只发 FIN，仍占用并发额度。
func discardStream(stream tcp.Stream) error {
	_ = stream.SetDeadline(time.Now())
	if reader, ok := stream.(interface{ CloseRead() error }); ok {
		_ = reader.CloseRead()
	}
	return stream.Close()
}

func (c *Client) request(ctx context.Context, frame *protocol.Frame, want protocol.Type) (tcp.Stream, error) {
	ctx, cancel := context.WithTimeout(ctx, DialTimeout)
	defer cancel()
	stream, err := tcp.OpenStreamContext(ctx, c.session)
	if err != nil {
		return nil, fmt.Errorf("userclient: open stream: %w", err)
	}
	ready := false
	defer func() {
		if !ready {
			_ = discardStream(stream)
		}
	}()
	deadline, _ := ctx.Deadline()
	if err := stream.SetDeadline(deadline); err != nil {
		return nil, err
	}
	stop := cancelStream(ctx, stream)
	reply, err := exchange(stream, frame, want)
	stop()
	if err != nil {
		return nil, fmt.Errorf("userclient: request: %w", err)
	}
	if !reply.OK {
		if want == protocol.AuthResult {
			return nil, &AuthError{Reply: reply}
		}
		return nil, errors.New("userclient: forward denied: " + reply.Reason)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := stream.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	ready = true
	return stream, nil
}

func exchange(stream tcp.Stream, frame *protocol.Frame, want protocol.Type) (protocol.Reply, error) {
	if err := protocol.NewEncoder(stream).WriteFrame(frame); err != nil {
		return protocol.Reply{}, err
	}
	response, err := protocol.NewDecoder(stream).ReadFrame()
	if err != nil {
		return protocol.Reply{}, err
	}
	if response.Type != want {
		return protocol.Reply{}, fmt.Errorf("%w: unexpected reply %d", protocol.ErrProtocol, response.Type)
	}
	payload, err := protocol.ReadPayload(response)
	if err != nil {
		return protocol.Reply{}, err
	}
	return protocol.ParseReply(payload)
}

func cancelStream(ctx context.Context, stream tcp.Stream) func() {
	return routine.OnCancel(ctx, "userclient.stream.cancel", func() {
		_ = stream.SetDeadline(time.Now())
	})
}

// Done 在数据会话关闭时收到通知。
func (c *Client) Done() <-chan struct{} { return c.session.CloseChan() }

// Close 幂等关闭数据和控制会话，并等待控制监听退出。
func (c *Client) Close() error {
	err := c.session.Close()
	if c.control != nil {
		_ = c.control.Close()
	}
	return err
}
