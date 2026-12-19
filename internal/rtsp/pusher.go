package rtsp

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/auth"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/conn"
	"github.com/bluenviron/gortsplib/v5/pkg/headers"

	"github.com/gowvp/go-zlmediakit/internal/proxy"
	"github.com/gowvp/go-zlmediakit/internal/version"
)

// Pusher 每次发布使用独立会话，断开后的重试由代理决定。
type Pusher struct {
	rawURL    string
	UDP       bool
	Published func()
	Counter   *proxy.PushCounter
	Timeout   time.Duration
}

// NewPusher 保存包含查询串和凭据的原始地址，连接时再拆分两者。
func NewPusher(raw string) *Pusher { return &Pusher{rawURL: raw} }

// Run 从源的配置包生成 SDP，握手后持续发送媒体，断线时中止阻塞中的读源操作。
func (p *Pusher) Run(ctx context.Context, src proxy.MediaSource) error {
	return p.run(ctx, &publishStream{}, src)
}

// run 共用握手和停机逻辑，原生订阅已经提供轨道描述，不再读配置包。
func (p *Pusher) run(ctx context.Context, stream *publishStream, src proxy.MediaSource) error {
	u, err := ParseClientURL(p.rawURL)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if src != nil {
		if err := stream.prepare(ctx, src); err != nil {
			return err
		}
	}
	c, err := p.dialPublish(ctx, u)
	if err != nil {
		return err
	}
	defer c.close()
	defer func() {
		for _, u := range c.udp {
			u.close()
		}
	}()
	stop := context.AfterFunc(ctx, c.close)
	defer stop()
	if err = c.publish(ctx, stream, src, cancel); ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return err
}

// publishConn 复用 gortsplib 的报文与鉴权，官方金样要求第一条为 ANNOUNCE，Client 会强制先发 OPTIONS。
type publishConn struct {
	net.Conn
	wire    *conn.Conn
	url     *ClientURL
	sender  *auth.Sender
	seq     int
	session string
	cfg     *Pusher
	udp     []*publishUDP
}

// dialPublish 将 TLS 握手也纳入取消和连接超时，避免对端沉默时一直阻塞。
func (p *Pusher) dialPublish(ctx context.Context, u *ClientURL) (*publishConn, error) {
	d := &net.Dialer{Timeout: p.timeout()}
	dial := d.DialContext
	if u.Scheme == "rtsps" {
		dial = (&tls.Dialer{NetDialer: d}).DialContext
	}
	c, err := dial(ctx, "tcp", u.address())
	if err != nil {
		return nil, err
	}
	c = p.Counter.Track(c)
	return &publishConn{cfg: p, Conn: c, wire: conn.NewConn(bufio.NewReader(c), c), url: u}, nil
}

// close 同时中断握手和媒体收发，允许取消和正常退出同时清理。
func (c *publishConn) close() {
	_ = c.Conn.Close() // 尽力清理：取消和对端断开时连接可能已经关闭
}

// publish 在握手后只让一个协程读取反馈，媒体写入与会话结束各自负责一个方向。
func (c *publishConn) publish(ctx context.Context, s *publishStream, src proxy.MediaSource, cancel context.CancelCauseFunc) error {
	if err := c.SetDeadline(time.Now().Add(c.cfg.timeout())); err != nil {
		return err
	}
	if err := c.announce(s); err != nil {
		return err
	}
	if err := c.SetDeadline(time.Time{}); err != nil {
		return err
	}
	if c.cfg.Published != nil {
		c.cfg.Published()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			v, err := c.wire.Read()
			if err != nil {
				cancel(err)
				return
			}
			if f, ok := v.(*base.InterleavedFrame); ok {
				s.feedback(f)
			}
		}
	}()
	defer func() { c.close(); <-done }()
	if src == nil {
		return s.sendLocal(ctx, c)
	}
	return s.send(ctx, c, src)
}

// announce 根据对端答复分配交织通道，不能假定视频永远在通道零。
func (c *publishConn) announce(s *publishStream) error {
	req := &base.Request{Method: base.Announce, URL: c.url.uri, Header: base.Header{"Content-Type": {"application/sdp"}}, Body: []byte(LiveSDP(s.tracks))}
	if _, err := c.request(req); err != nil {
		return err
	}
	for i, t := range s.tracks {
		u := c.url.uri.Clone()
		u.Path = strings.TrimSuffix(u.Path, "/") + "/" + t.Control
		if u.RawPath != "" {
			u.RawPath = strings.TrimSuffix(u.RawPath, "/") + "/" + t.Control
		}
		if err := c.setupPublish(s, u, i); err != nil {
			return err
		}
	}
	_, err := c.request(&base.Request{Method: base.Record, URL: c.url.uri, Header: base.Header{"Range": {"npt=0.000-"}}})
	return err
}

// request 在首次 401 时处理质询，重试与后续命令共用鉴权状态，每次发送递增序号。
func (c *publishConn) request(req *base.Request) (*base.Response, error) {
	for {
		c.seq++
		req.Header["CSeq"] = base.HeaderValue{strconv.Itoa(c.seq)}
		req.Header["User-Agent"] = base.HeaderValue{version.ServerName()}
		if c.session != "" {
			req.Header["Session"] = base.HeaderValue{c.session}
		}
		if c.sender != nil {
			c.sender.AddAuthorization(req)
		}
		if err := c.wire.WriteRequest(req); err != nil {
			return nil, err
		}
		res, err := c.wire.ReadResponse()
		if err != nil {
			return nil, err
		}
		if res.StatusCode == base.StatusUnauthorized && c.sender == nil && c.url.User != "" {
			c.sender = &auth.Sender{User: c.url.User, Pass: c.url.Password, WWWAuth: res.Header["WWW-Authenticate"]}
			if err := c.sender.Initialize(); err != nil {
				return nil, err
			}
			continue
		}
		if res.StatusCode != base.StatusOK {
			return nil, fmt.Errorf("rtsp: %s %d %s", req.Method, res.StatusCode, res.StatusMessage)
		}
		if h := res.Header["Session"]; len(h) > 0 {
			var session headers.Session
			if err := session.Unmarshal(h); err != nil {
				return nil, err
			}
			c.session = session.Session
		}
		return res, nil
	}
}

// timeout 允许代理覆盖握手时限，独立运行时沿用客户端默认值。
func (p *Pusher) timeout() time.Duration {
	if p.Timeout > 0 {
		return p.Timeout
	}
	return clientTimeout
}

// setupPublish 只在对端确认对应传输类型和合法端口后启用该轨道。
// 允许超长：一次 SETUP 的本地端口、请求和对端协商结果必须在同一作用域内配对。
func (c *publishConn) setupPublish(s *publishStream, u *base.URL, i int) error {
	transport := fmt.Sprintf(`RTP/AVP/TCP;unicast;interleaved=%d-%d;mode="RECORD"`, 2*i, 2*i+1)
	var udp *publishUDP
	if c.cfg.UDP {
		a, b, port, err := BindUDPPair(c.LocalAddr().(*net.TCPAddr).IP)
		if err != nil {
			return err
		}
		udp = &publishUDP{sockets: [2]*net.UDPConn{a, b}, counter: c.cfg.Counter}
		c.udp = append(c.udp, udp)
		transport = fmt.Sprintf(`RTP/AVP;unicast;client_port=%d-%d;mode="RECORD"`, port, port+1)
	}
	res, err := c.request(&base.Request{Method: base.Setup, URL: u, Header: base.Header{"Transport": {transport}}})
	if err != nil {
		return err
	}
	var th headers.Transport
	if err := th.Unmarshal(res.Header["Transport"]); err != nil {
		return err
	}
	ch := 2 * i
	if udp == nil {
		if th.InterleavedIDs == nil || th.InterleavedIDs[0] < 0 || th.InterleavedIDs[1] > 255 || th.InterleavedIDs[1] != th.InterleavedIDs[0]+1 {
			return errors.New("rtsp: 交织通道无效")
		}
		ch = th.InterleavedIDs[0]
	} else {
		if th.Protocol != headers.TransportProtocolUDP || th.ServerPorts == nil {
			return errors.New("rtsp: 缺少 UDP 服务端口")
		}
		peer := c.RemoteAddr().(*net.TCPAddr)
		for j, port := range *th.ServerPorts {
			if port <= 0 || port > 65535 {
				return errors.New("rtsp: UDP 服务端口无效")
			}
			udp.remote[j] = net.UDPAddr{IP: peer.IP, Port: port, Zone: peer.Zone}
		}
	}
	t := s.tracks[i]
	if err := s.setup(t, uint8(ch)); err != nil {
		return err
	}
	s.channels[t.Type].udp = udp
	return nil
}
