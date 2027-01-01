package rtmp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/traffic"
)

// endKind 表示会话为什么结束，决定推流端断开后要不要保留流等待续推。
type endKind int

const (
	// 管理时限和流量阈值都先在 32 位无符号数内换算，保留负值和乘法溢出的官方行为。
	millisPerSecond = uint32(time.Second / time.Millisecond)
	bytesPerKB      = uint32(1024)
)

const (
	// endShutdown 是会话自己决定关闭（鉴权失败、协议错误、deleteStream、被管理接口关闭等），不保留流。
	endShutdown endKind = iota

	// endTimeout 是握手超时或推流端长时间没有数据，视为异常断开。
	endTimeout

	// endPeer 是对端关闭、连接重置或写出失败，视为异常断开。
	endPeer
)

// stage 是连接所处的握手阶段。
type stage int

const (
	stageC0C1   stage = iota // 等待客户端的 C0 和 C1
	stageC2                  // 等待客户端的 C2
	stageChunks              // 握手结束，解析分块
)

// errTooMuchData 表示还没处理的数据积压超过了解析缓存上限。
var errTooMuchData = errors.New("rtmp: 积压的未解析数据太多")

// readResult 是读协程交给主循环的一次读取结果。
type readResult struct {
	data []byte
	err  error
	pool *netx.TCPReadBlocks
}

// session 是一条 RTMP 连接的全部状态。所有字段只在主循环（run）所在的 goroutine 里读写，
// 其他 goroutine 通过信箱把要做的事交给主循环，所以不需要加锁。
type session struct {
	srv  *Server
	cfg  Config // 连接建立时的协议配置；管理时限与流量阈值按事件读取
	conn *netx.Conn
	peer Peer
	log  *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc
	reads  chan readResult
	mail   *mailbox

	// 握手与输入。
	stage  stage
	in     []byte
	parser *chunkParser

	// 输出与协议计数。
	out               []byte
	mediaSpans        [][]byte // 裸TCP派生媒体输出的会话独占描述符暂存
	wireSpans         net.Buffers
	mediaHeader       [16]byte
	mediaContinuation [5]byte
	chunkSizeOut      int
	windowSize        uint32
	bytesSent         uint64
	bytesSentLast     uint64
	bytesRecv         uint64
	bytesRecvLast     uint64
	dataStarted       bool
	controlStream     uint32
	totalBytes        uint64
	trafficCounter    *traffic.Counter
	trafficPlayer     bool
	created           time.Time
	lastRecv          time.Time
	closing           bool
	endKind           endKind
	endErr            error
	dead              bool

	// 会话状态。
	info              MediaInfo
	reqID             float64
	publisher         Publisher
	owner             bool
	continuePush      time.Duration
	pushMeta          any
	metaSent          bool
	preConfig         []*Packet
	untrackPlayer     func()
	sub               playbackSubscription
	lazySub           SessionSubscription
	subReady          <-chan struct{}
	subC              <-chan packetItem
	replayBeforeMerge int // 订阅时的历史长度；最后一包刷出后才启用合并发送。
	socketMerged      bool
}

// playbackSubscription 是会话两种读取方式共用的生命周期接口。
type playbackSubscription interface {
	Close()
	Err() error
	ReplayLen() int
}

// newSession 为一条已接受的连接创建会话。
func newSession(srv *Server, c *netx.Conn) *session {
	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now()
	s := &session{
		srv:          srv,
		cfg:          srv.cfg(),
		conn:         c,
		ctx:          ctx,
		cancel:       cancel,
		reads:        make(chan readResult),
		mail:         newMailbox(),
		parser:       newChunkParser(),
		chunkSizeOut: defaultChunkSize,
		created:      now,
		lastRecv:     now,
		log:          srv.log.With("id", c.ID),
	}
	s.peer = Peer{ID: c.ID, Remote: c.RemoteAddr(), Local: c.LocalAddr(), Close: s.closeByOwner}
	s.info.Protocol = schemaRTMP
	if s.cfg.Secure {
		s.info.Protocol = "rtmps"
	}
	return s
}

// closeByOwner 让会话以“主动关闭”的方式结束，可以在任意 goroutine 里调用。
func (s *session) closeByOwner() {
	s.mail.put(func(alive bool) {
		if alive {
			s.shutdown(endShutdown, errors.New("rtmp: 被媒体源所有者关闭"))
		}
	})
}

// run 是会话主循环：依次处理读到的数据、其他 goroutine 投递的任务、播放数据和定时检查，
// 每处理完一件事就把积累的输出一次写出。循环结束后统一收尾。
func (s *session) run() {
	go s.readLoop()
	tick := time.NewTicker(manageInterval)
	defer tick.Stop()
	for !s.closing {
		select {
		case r := <-s.reads:
			s.onRead(r)
		case <-s.mail.signal:
			for _, fn := range s.mail.take() {
				fn(!s.closing)
			}
		case it, ok := <-s.subC:
			s.onPlayItem(it, ok)
		case <-s.subReady:
			s.onLazyPlayItem()
		case <-tick.C:
			s.onManager()
		}
		s.flush()
	}
	s.cleanup()
}

// readLoop 不停地从连接读数据交给主循环，读出错（包括连接被关闭）后结束。
// 按自适应读尺寸共享有限缓存；连接闲置等待netpoll时不持有块。
var readBlockPools = map[int]*netx.TCPReadBlocks{
	4 * 1024:  netx.NewTCPReadBlocks(4 * 1024),
	8 * 1024:  netx.NewTCPReadBlocks(8 * 1024),
	16 * 1024: netx.NewTCPReadBlocks(16 * 1024),
	32 * 1024: netx.NewTCPReadBlocks(32 * 1024),
	64 * 1024: netx.NewTCPReadBlocks(64 * 1024),
}

// readLoop 从连接持续读取，由主循环同步消费并归还共享缓冲；按实际读取量调整下一档。
// 允许超长：共享块获取、会话交接、取消归还与尺寸更新必须保持同一顺序。
func (s *session) readLoop() {
	size, small := minReadBufferSize, 0
	reader := netx.NewTCPBlockReader(s.conn.Conn)
	for {
		var r readResult
		if reader != nil {
			r.pool = readBlockPools[size]
			r.data, r.err = s.conn.ReadBlock(reader, r.pool)
		} else {
			buf := make([]byte, size)
			n, err := s.conn.Read(buf)
			r.data, r.err = buf[:n], err
		}
		n := len(r.data)
		select {
		case s.reads <- r:
		case <-s.ctx.Done():
			if r.pool != nil && r.data != nil {
				r.pool.Release(r.data)
			}
			return
		}
		if r.err != nil {
			return
		}
		// 只调整下一次Read尺寸，当前切片仍独占至解析完成；不改变TCP字节序或分块上限。
		switch {
		case n == size:
			size = min(size*2, readBufferSize)
			small = 0
		case n <= size/4:
			small++
			if small >= smallReadWindow {
				size = max(size/2, minReadBufferSize)
				small = 0
			}
		default:
			small = 0
		}
	}
}

// onRead 处理读协程交来的一次读取结果。连接是被本端或管理接口关闭的（net.ErrClosed）算主动关闭，
// 对端关闭、重置等算异常断开。
func (s *session) onRead(r readResult) {
	if r.pool != nil && r.data != nil {
		borrowed := len(s.in) == 0
		defer func() {
			// 只复制未解析尾部，避免后续复用覆盖尚需解析的数据。
			if borrowed && len(s.in) != 0 {
				s.in = bytes.Clone(s.in)
			}
			r.pool.Release(r.data)
		}()
	}
	if len(r.data) > 0 {
		if err := s.onRecv(r.data); err != nil {
			s.shutdown(endShutdown, err)
			return
		}
	}
	if r.err != nil {
		kind := endPeer
		if errors.Is(r.err, net.ErrClosed) {
			kind = endShutdown
		}
		s.shutdown(kind, r.err)
	}
}

// onRecv 接管读协程独占的数据：先检查积压量，再推进握手或分块解析。
// 无上次残余时直接使用当前缓冲；消息体仍由分块解析器独立持有。
func (s *session) onRecv(data []byte) error {
	s.lastRecv = time.Now()
	s.totalBytes += uint64(len(data))
	if s.trafficCounter != nil && !s.trafficPlayer {
		s.trafficCounter.In(len(data))
	}
	if len(s.in) > maxParseBuffer {
		return fmt.Errorf("%w: %d 字节", errTooMuchData, len(s.in))
	}
	if len(s.in) == 0 {
		s.in = data
	} else {
		s.in = append(s.in, data...)
	}
	for !s.closing {
		more, err := s.step()
		if err != nil || !more {
			return err
		}
	}
	return nil
}

// step 按当前阶段处理输入缓冲，返回是否取得了进展（取得进展后要再试一次，因为缓冲里可能还有后续阶段的数据）。
func (s *session) step() (bool, error) {
	switch s.stage {
	case stageC0C1:
		if len(s.in) < c0c1Size {
			return false, nil
		}
		reply, err := serverHandshake(s.in[:c0c1Size])
		if err != nil {
			return false, err
		}
		s.out = append(s.out, reply...)
		s.consume(c0c1Size)
		s.stage = stageC2
		return true, nil
	case stageC2:
		if len(s.in) < handshakeBlock {
			return false, nil
		}
		s.consume(handshakeBlock)
		s.stage = stageChunks
		return true, nil
	}
	n, err := s.parser.parse(s.in, s.handleMessage)
	s.consume(n)
	return false, err
}

// consume 丢弃输入缓冲开头已经处理的 n 字节；全部处理完时释放缓冲。
func (s *session) consume(n int) {
	s.in = s.in[n:]
	if len(s.in) == 0 {
		s.in = nil
	}
}

// flush 把积累的输出写到连接上；写失败说明连接已不可用，按异常断开处理。
func (s *session) flush() {
	if len(s.out) == 0 {
		return
	}
	// 官方 onSendRawData 在交给套接字之前计入所有握手、控制和媒体数据。
	s.totalBytes += uint64(len(s.out))
	n, err := s.conn.Write(s.out)
	if s.trafficCounter != nil && s.trafficPlayer {
		s.trafficCounter.Out(n)
	}
	s.out = s.out[:0]
	if err != nil {
		s.shutdown(endPeer, err)
	}
}

// onManager 是每隔 manageInterval 执行一次的超时检查：
// 超过握手时限仍然既没推流也没播放的连接，以及推流后太久没收到任何数据的连接，都被断开。
func (s *session) onManager() {
	cfg := s.srv.cfg() // 同一次检查用同一份配置，避免热更新时混用两套时限。
	hs := time.Duration(uint32(cfg.HandshakeSeconds)*millisPerSecond) * time.Millisecond
	ka := time.Duration(uint32(cfg.KeepAliveSeconds)*millisPerSecond) * time.Millisecond
	if time.Since(s.created) > hs && s.sub == nil && s.publisher == nil {
		s.shutdown(endTimeout, errors.New("rtmp: 非法连接，握手后长时间没有推流或播放"))
	}
	if s.publisher != nil && time.Since(s.lastRecv) > ka {
		s.shutdown(endTimeout, errors.New("rtmp: 推流端长时间没有发送数据"))
	}
}

// shutdown 标记会话需要结束；只有第一次调用生效。真正的收尾在主循环退出后的 cleanup 里做，
// 因此调用它之前已经排队的输出仍然会被写出。
func (s *session) shutdown(kind endKind, cause error) {
	if s.closing {
		return
	}
	s.closing, s.endKind, s.endErr = true, kind, cause
}

// post 把一个函数投递给主循环执行，会话已经结束时返回 false。
func (s *session) post(fn func(alive bool)) bool {
	return s.mail.put(fn)
}

// logPath 分别去掉应用名和流名中的查询串。路径缺段时这两个字段可能保留原始输入，不能改动鉴权使用的值。
func (s *session) logPath() string {
	app, _, _ := strings.Cut(s.info.App, "?")
	stream, _, _ := strings.Cut(s.info.Stream, "?")
	return "/" + app + "/" + stream
}

// logURL 只在日志里保留主机名。应用名里的 vhost 参数可能连着后续流路径和查询串，鉴权仍需原值。
func (s *session) logURL() string {
	host := s.info.Vhost
	if i := strings.IndexAny(host, "/?"); i >= 0 {
		host = host[:i]
	}
	return host + s.logPath()
}

// cleanup 在主循环结束后做收尾：上报流量、释放推流和订阅、处理还在信箱里的任务、关闭连接。
func (s *session) cleanup() {
	s.dead = true
	s.trafficCounter.Close()
	s.cancel()
	duration := time.Since(s.created)
	s.log.Info("RTMP 连接断开", "player", !s.owner, "url", s.logURL(), "reason", errText(s.endErr),
		"seconds", int(duration.Seconds()))
	s.reportFlow(duration)
	if s.publisher != nil {
		s.stopPublisher()
	}
	s.stopPlaying()
	for _, fn := range s.mail.close() {
		fn(false)
	}
	_ = s.conn.Close() // 尽力清理：连接可能已经被对端或管理接口关闭
}

// stopPublisher 结束推流：异常断开且配置了续推时，让流再保留一段时间等待同一个推流器重新连上。
func (s *session) stopPublisher() {
	var hold time.Duration
	if s.endKind != endShutdown {
		hold = s.continuePush
	}
	s.publisher.Stop(hold)
	s.publisher = nil
}

// reportFlow 在断开时只按当时生效的阈值判断一次，收发总量达标后，把流量统计交给 Handler（Handler 没实现 FlowReporter 就跳过）。
func (s *session) reportFlow(duration time.Duration) {
	r, ok := s.srv.handler.(FlowReporter)
	if !ok || s.totalBytes < uint64(uint32(s.srv.cfg().FlowThresholdKB)*bytesPerKB) {
		return
	}
	r.FlowReport(FlowReport{
		Info:     s.info,
		Peer:     s.peer,
		Bytes:    s.totalBytes,
		Duration: duration.Truncate(time.Second),
		IsPlayer: !s.owner,
	})
}

// errText 把可能为空的错误转成日志里的文字。
func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// bindTraffic 在流鉴权成功后关联本次 RTMP 会话。
func (s *session) bindTraffic(player bool) {
	s.trafficCounter.Close()
	s.trafficCounter = nil
	s.trafficPlayer = player
	if h, ok := s.srv.handler.(interface {
		OpenTraffic(MediaInfo) *traffic.Counter
	}); ok {
		s.trafficCounter = h.OpenTraffic(s.info)
	}
}
