package rtmp

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/proxy"
)

const (
	// playTransaction 是建流后的第一条播放或发布命令，后续控制继续递增。
	playTransaction = 3
	// 只追踪最近的未确认命令，避免上游不回应时无限增长或阻塞新的控制。
	maxPendingControls = 64
	// clientTimeout 限制从拨号到收到播放或发布确认的总时间，和官方客户端保持一致。
	clientTimeout = 10 * time.Second
	// mediaTimeout 限制播放过程中没有音视频数据的时间，控制消息不续期。
	mediaTimeout = 5 * time.Second
)

// playbackRequest 记录已发出的命令，事务号为零的 onStatus 需要按发送顺序匹配。
type playbackRequest struct {
	id     uint32
	action string
}

// Client 维护一条连接的协议状态，每次代理运行独占一个实例。
type Client struct {
	u                       *ClientURL
	conn                    net.Conn
	parser                  *chunkParser
	in                      []byte
	msgQueue                []*message
	readErr                 error
	window, received, acked uint64
	streamID                uint32
	chunkOut                int
	publishing              bool
	onPublished             func()
	onPlaying               func()
	controlMu               sync.Mutex
	paused                  atomic.Bool
	durationMS              atomic.Uint32
	requestID               uint32
	pending                 []playbackRequest
	counter                 *proxy.PushCounter
	pullSink                proxy.MediaSink
	handshakeTimeout        time.Duration
	streaming               bool
	writeMu                 sync.Mutex
	closeOnce               sync.Once
	closeErr                error
}

// NewClient 在拨号之前解析地址，便于上层区分地址错误与连接错误。
func NewClient(rawURL string) (*Client, error) {
	u, err := ParseClientURL(rawURL)
	if err != nil {
		return nil, err
	}
	return &Client{u: u, parser: newChunkParser(), chunkOut: defaultChunkSize}, nil
}

// Close 允许取消回调和正常清理同时关闭已建立的连接。
func (c *Client) Close() error {
	if c.conn == nil {
		return nil
	}
	c.closeOnce.Do(func() { c.closeErr = c.conn.Close() })
	return c.closeErr
}

// shutdown 在取消或失败时打断读写，保留原始错误。
func (c *Client) shutdown() {
	_ = c.Close() // 尽力清理：上层需要返回引起断开的错误
}

// Dial 将拨号和握手纳入同一个截止时间，后续创建流时沿用这个期限。
func (c *Client) Dial(ctx context.Context) error {
	addr := net.JoinHostPort(c.u.Host, strconv.Itoa(c.u.Port))
	timeout := c.handshakeTimeout
	if timeout <= 0 {
		timeout = clientTimeout
	}
	deadline := time.Now().Add(timeout)
	d := &net.Dialer{Deadline: deadline}
	var err error
	if c.u.Scheme == "rtmps" {
		// ZLToolKit 的 SSLBox 默认接受无效证书，官方镜像也使用自签名证书。
		td := tls.Dialer{NetDialer: d, Config: &tls.Config{InsecureSkipVerify: true}}
		c.conn, err = td.DialContext(ctx, "tcp", addr)
	} else {
		c.conn, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return c.result(ctx, err)
	}
	c.conn = c.counter.Track(c.conn)
	c.conn = proxy.TrackPull(c.pullSink, c.conn)
	stop := context.AfterFunc(ctx, c.shutdown)
	defer stop()
	if err = c.conn.SetDeadline(deadline); err == nil {
		err = c.handshake(ctx, deadline)
	}
	if err == nil {
		err = c.connect()
	}
	if err != nil {
		c.shutdown()
	}
	return c.result(ctx, err)
}

// result 优先报告主动取消，再按所处阶段映射网络超时，避免把关闭连接误报成对端拒绝。
func (c *Client) result(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	var n net.Error
	if errors.As(err, &n) && n.Timeout() {
		if c.publishing {
			return errors.New("publish rtmp timeout")
		}
		if c.streaming {
			return errors.New("receive rtmp timeout")
		}
		return errors.New("play rtmp timeout")
	}
	return err
}

// connect 按播放或发布分别声明能力，避免对端选择客户端没有声明的轨道。
func (c *Client) connect() error {
	args := Object{"app": c.u.App, "tcUrl": c.u.TcURL, "fourCcList": StrictArray{"av01", "vp09", "hvc1"}}
	if c.publishing {
		args["type"], args["swfUrl"] = "nonprivate", c.u.TcURL
		if err := c.writeControl(msgSetChunk, binary.BigEndian.AppendUint32(nil, serverChunkSize)); err != nil {
			return err
		}
		c.chunkOut = serverChunkSize
	} else {
		args["fpad"], args["capabilities"], args["videoFunction"] = false, 15, 1
		args["audioCodecs"], args["videoCodecs"] = 0x0400, 0x0080
	}
	_, err := c.request(1, "connect", args)
	return err
}

// request 用事务号关联响应，只等待本次请求，跳过异步通知。
func (c *Client) request(id float64, name string, arg any) (any, error) {
	if err := c.writeMessage(TypeCmd, 0, EncodeAMF0(name, id, arg), 0, chunkSystem); err != nil {
		return nil, err
	}
	for {
		m, err := c.readNextMessage()
		if err != nil {
			return nil, err
		}
		cmd, err := clientCommand(m)
		if err != nil {
			return nil, err
		}
		if cmd.id != id || (cmd.name != "_result" && cmd.name != "_error") {
			continue
		}
		if name == "connect" || cmd.name == "_error" {
			if err := cmd.status(name); err != nil {
				return nil, err
			}
			if cmd.name == "_error" {
				return nil, fmt.Errorf("%s 失败", name)
			}
		}
		return cmd.value, nil
	}
}

// start 在服务器确认动作后解除建连截止时间，运行阶段再单独限制读写。
func (c *Client) start(action string, arg any) error {
	value, err := c.request(2, "createStream", nil)
	if err != nil {
		return err
	}
	sid, ok := value.(float64)
	if !ok || !(sid >= 1 && sid <= math.MaxUint32) || sid != math.Trunc(sid) {
		return errors.New("rtmp: 无效的流 ID")
	}
	c.streamID = uint32(sid)
	body := EncodeAMF0(action, playTransaction, nil, c.u.streamName(), arg)
	if err = c.writeMessage(TypeCmd, c.streamID, body, 0, chunkSystem); err != nil {
		return err
	}
	for {
		m, err := c.readNextMessage()
		if err != nil {
			return err
		}
		cmd, err := clientCommand(m)
		if err != nil {
			return err
		}
		if cmd.name != "onStatus" && cmd.name != "_error" {
			continue
		}
		if err := cmd.status(action); err != nil {
			return err
		}
		c.streaming = true
		return c.conn.SetDeadline(time.Time{})
	}
}

// Play 在每个媒体包到达时刷新接收期限，暂停时用心跳维持连接。
// 允许超长：建流、接收超时和暂停后的心跳共用同一个读循环，避免不同协程竞争连接期限。
func (c *Client) Play(ctx context.Context, sink proxy.MediaSink) error {
	stop := context.AfterFunc(ctx, c.shutdown)
	defer stop()
	if err := c.start("play", -2000); err != nil {
		return c.result(ctx, err)
	}
	if c.onPlaying != nil {
		c.onPlaying()
	}
	deadline := time.Now().Add(mediaTimeout)
	for ctx.Err() == nil {
		if err := c.conn.SetReadDeadline(deadline); err != nil {
			return c.result(ctx, err)
		}
		m, err := c.readNextMessage()
		if errors.Is(err, os.ErrDeadlineExceeded) && c.paused.Load() {
			c.readErr = nil
			body := binary.BigEndian.AppendUint16(nil, ucPingRequest)
			if err := c.writeControl(msgUserControl, binary.BigEndian.AppendUint32(body, uint32(time.Now().Unix()))); err != nil {
				return c.result(ctx, err)
			}
			deadline = time.Now().Add(mediaTimeout)
			continue
		}
		if err != nil {
			return c.result(ctx, err)
		}
		if m.typ == TypeAudio || m.typ == TypeVideo {
			deadline = time.Now().Add(mediaTimeout)
			err = sink.WritePacket(m.typ, m.timestamp, m.body)
		} else {
			err = c.deliverClientMessage(m, sink)
			if c.paused.Load() {
				deadline = time.Now().Add(mediaTimeout)
			}
		}
		if err != nil {
			return err
		}
	}
	return context.Cause(ctx)
}

// Publish 并行接收服务器控制消息，对端断开时直接取消本地媒体订阅。
func (c *Client) Publish(ctx context.Context, src proxy.MediaSource) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stop := context.AfterFunc(ctx, c.shutdown)
	defer stop()
	if err := c.start("publish", "live"); err != nil {
		return c.result(ctx, err)
	}
	if c.onPublished != nil {
		c.onPublished()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		cancel(c.watchPublisher())
	}()
	defer func() { c.shutdown(); <-done }()
	if meta, ok := src.MetaData(); ok {
		body := EncodeAMF0("@setDataFrame", "onMetaData", meta)
		if err := c.writeMessage(TypeData, c.streamID, body, 0, chunkRequestAfter); err != nil {
			return c.result(ctx, err)
		}
	}
	for ctx.Err() == nil {
		typ, stamp, payload, err := src.ReadPacket(ctx)
		if err != nil {
			return c.result(ctx, err)
		}
		if err = c.sendPacket(typ, stamp, payload); err != nil {
			return c.result(ctx, err)
		}
	}
	return context.Cause(ctx)
}

// watchPublisher 监控发布后的拒绝和断开，同时让读循环及时处理服务器的 Ping。
func (c *Client) watchPublisher() error {
	for {
		m, err := c.readNextMessage()
		if err != nil {
			return err
		}
		if err := c.deliverClientMessage(m, nil); err != nil {
			return err
		}
	}
}

// sendPacket 按轨道选择块流，更新元数据时和首次发布使用同一个前缀。
func (c *Client) sendPacket(typ byte, stamp uint32, payload []byte) error {
	csid := chunkAudio
	switch typ {
	case TypeVideo:
		csid = chunkVideo
	case TypeData:
		csid = chunkRequestAfter
		dec := newAMFDecoder(payload, 0)
		name, err := dec.loadString()
		if err != nil {
			return err
		}
		if name == "onMetaData" {
			payload = append(EncodeAMF0("@setDataFrame"), payload...)
		}
	}
	return c.writeMessage(typ, c.streamID, payload, stamp, csid)
}

// Puller 每次运行独立建连，让代理层自行安排重试。
type Puller struct {
	// Connected 在收到媒体之前交出当前连接地址，代理可以直接登记本次来源。
	Connected func(Peer)
	rawURL    string
	client    atomic.Pointer[Client]
}

// Pause 通过已建立的消息流控制上游，暂停期间由读循环发送心跳。
func (p *Puller) Pause(paused bool) error {
	c := p.client.Load()
	if c == nil {
		return nil
	}
	c.controlMu.Lock()
	defer c.controlMu.Unlock()
	return c.sendPlayback("pause", paused)
}

// sendPlayback 在控制锁内先写命令再登记，读循环拿到同一把锁时能看到对应请求。
func (c *Client) sendPlayback(name string, value any) error {
	c.requestID++
	body := EncodeAMF0(name, float64(c.requestID), nil, value)
	if err := c.writeMessage(TypeCmd, c.streamID, body, 0, chunkSystem); err != nil {
		return err
	}
	action := "Seek"
	if name == "pause" {
		action = "Pause"
		if value == false {
			action = "Unpause"
		}
	}
	if len(c.pending) == maxPendingControls {
		c.pending = c.pending[1:]
	}
	c.pending = append(c.pending, playbackRequest{id: c.requestID, action: action})
	return nil
}

// SeekTo 将接口秒数限制在元数据时长内，官方 RTMP 对未知时长的直播流发送零毫秒。
func (p *Puller) SeekTo(seconds uint32) error {
	c := p.client.Load()
	if c == nil {
		return nil
	}
	c.controlMu.Lock()
	defer c.controlMu.Unlock()
	if c.paused.Load() {
		if err := c.sendPlayback("pause", false); err != nil {
			return err
		}
	}
	ms := min(uint64(seconds)*1000, uint64(c.durationMS.Load()))
	return c.sendPlayback("seek", float64(ms))
}

// NewPuller 保存原始地址，避免重试时重编码查询串。
func NewPuller(rawURL string) *Puller { return &Puller{rawURL: rawURL} }

// Run 在所有退出路径释放接收端，让本地媒体源及时注销。
func (p *Puller) Run(ctx context.Context, sink proxy.MediaSink) (err error) {
	defer func() {
		if e := sink.Close(); e != nil {
			err = errors.Join(err, e)
		}
	}()
	cli, err := NewClient(p.rawURL)
	if err != nil {
		return err
	}
	defer cli.shutdown()
	cli.pullSink = sink
	if err = cli.Dial(ctx); err != nil {
		return err
	}
	if p.Connected != nil {
		p.Connected(Peer{Local: cli.conn.LocalAddr(), Remote: cli.conn.RemoteAddr()})
	}
	cli.onPlaying = func() { cli.requestID = playTransaction; p.client.Store(cli) }
	defer p.client.Store(nil)
	return cli.Play(ctx, sink)
}

// Pusher 把发布地址和单次运行的连接状态分离。
type Pusher struct {
	rawURL    string
	Published func()
	Counter   *proxy.PushCounter
	Timeout   time.Duration
}

// NewPusher 保存原始地址，让代理层可以并发发起发布。
func NewPusher(rawURL string) *Pusher { return &Pusher{rawURL: rawURL} }

// Run 在连接前声明发布角色，确保握手和 connect 都按推流方式执行。
func (p *Pusher) Run(ctx context.Context, src proxy.MediaSource) error {
	cli, err := NewClient(p.rawURL)
	if err != nil {
		return err
	}
	cli.publishing = true
	cli.onPublished, cli.counter, cli.handshakeTimeout = p.Published, p.Counter, p.Timeout
	defer cli.shutdown()
	if err = cli.Dial(ctx); err != nil {
		return err
	}
	return cli.Publish(ctx, src)
}
