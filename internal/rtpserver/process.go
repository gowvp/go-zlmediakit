package rtpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/traffic"
)

// ErrTimeout 表示收流处理对象因为长时间没有数据被移除，此时要发 on_rtp_server_timeout。
var ErrTimeout = errors.New("RtpProcess timeout")

// ErrShutdown 表示收流处理对象被主动关闭（closeStream、close_streams 等）。
var ErrShutdown = errors.New("close media")

// errNotRTP 表示收到的数据不是 RTP 包（版本不是 2，或负载类型落在 64~95 的 RTCP 区间）。
var errNotRTP = errors.New("not rtp packet")

// Process 是一路 RTP 推流（官方 RtpProcess）：负责首包鉴权、解码链、轨道和帧的缓存与转发、
// 超时检测和流量统计。同一个对象可能被多个连接共享（stream_id 固定的 TCP 被动模式），所以所有入口都加锁。
type Process struct {
	env       *Env
	info      media.MediaInfo
	onlyTrack OnlyTrack
	cfg       processConfig
	created   time.Time

	mu             sync.Mutex
	sock           *media.SockInfo
	authErr        string
	gb             *gbProcess
	psHistory      psHistoryGuard
	muxer          *media.Muxer
	cached         []func()
	cacheStart     time.Time
	totalBytes     uint64
	trafficCounter *traffic.Counter
	recv           *rtp.RecvContext
	lastFrame      time.Time
	pause          bool
	pauseSecs      uint32
	lastCheck      time.Time
	dts            uint64
	dumpRTP        *os.File
	dumpVideo      *os.File
	closed         bool

	srcMu    sync.Mutex
	onDetach func(error)
	sources  []*media.Source
	stop     chan struct{}
	stopOnce sync.Once
	talk     *talkTransport
}

// newProcess 创建收流处理对象并启动超时检测，创建后调用者要在不再使用时调用 Close。
func newProcess(env *Env, tuple media.MediaTuple, only OnlyTrack) *Process {
	now := env.now()
	p := &Process{
		env: env, onlyTrack: only, cfg: loadProcessConfig(env.Config), created: now,
		info:      media.MediaInfo{MediaTuple: tuple, Schema: rtpSchema},
		recv:      rtp.NewRecvContext(env.Clock),
		stop:      make(chan struct{}),
		lastFrame: now, lastCheck: now,
	}
	p.openDumps()
	go p.manage(env.checkInterval())
	return p
}

// openDumps 在 rtp_proxy.dumpDir 非空时打开 <stream>.rtp（原始 RTP 包，每包前带 2 字节长度）
// 和 <stream>.video（解码后的视频帧），方便排查。创建失败只告警，不影响收流。
func (p *Process) openDumps() {
	dir := p.cfg.dumpDir
	if dir == "" {
		return
	}
	open := func(ext string) *os.File {
		f, err := os.Create(filepath.Join(dir, p.info.Stream+ext))
		if err != nil {
			slog.Warn("创建 dump 文件失败", "dir", dir, "ext", ext, "err", err)
			return nil
		}
		return f
	}
	p.dumpRTP, p.dumpVideo = open(".rtp"), open(".video")
}

// SetOnDetach 设置对象被移除（超时、被关闭）时的回调。回调里不能再加锁调用本对象的方法。
func (p *Process) SetOnDetach(f func(error)) {
	p.srcMu.Lock()
	p.onDetach = f
	p.srcMu.Unlock()
}

// Tuple 返回这路流的标识。
func (p *Process) Tuple() media.MediaTuple { return p.info.MediaTuple }

// manage 每 3 秒检查一次是否超时，超时就通知移除。
func (p *Process) manage(interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-t.C:
			if !p.alive() {
				p.detach(ErrTimeout)
			}
		}
	}
}

// alive 判断是否还活着：暂停超时检测期间（最多 pauseSecs 秒，NAT 映射有效期一般不长）一直算活着，
// 否则看距离上一帧是否超过 rtp_proxy.timeoutSec。
func (p *Process) alive() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.env.now()
	if p.pause {
		if now.Sub(p.lastCheck) < time.Duration(p.pauseSecs)*time.Second {
			return true
		}
		p.pause = false
	}
	p.lastCheck = now
	timeout := time.Duration(p.env.Config.Snapshot().Uint64("rtp_proxy.timeoutSec")) * time.Second
	return now.Sub(p.lastFrame) < timeout
}

// PauseTimeout 暂停或恢复超时检测（pauseRtpCheck、resumeRtpCheck）。seconds 为 0 时按 300 秒；恢复时重置最后收帧时间。
func (p *Process) PauseTimeout(pause bool, seconds uint32) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pause = pause
	p.pauseSecs = seconds
	if seconds == 0 {
		p.pauseSecs = defaultPauseSeconds
	}
	p.lastCheck = p.env.now()
	if !pause {
		p.lastFrame = p.env.now()
	}
}

// detach 通知上层这个对象已经失效（超时或被关闭），由上层决定是否移除服务、断开连接。
func (p *Process) detach(reason error) {
	p.psHistory.block()
	// 输出遇到同名冲突时会同步关源，此时收流锁仍在当前协程手上。
	p.srcMu.Lock()
	f := p.onDetach
	p.srcMu.Unlock()
	if f != nil {
		slog.Warn("RTP 推流器移除", "stream", p.info.Stream, "reason", reason)
		f(reason)
	}
}

// isRTP 判断是不是 RTP 包：版本必须是 2，负载类型不能落在 64~95（那是 RTCP 的范围）。
func isRTP(data []byte) bool {
	if len(data) < 2 {
		return false
	}
	pt := data[1] & 0x7F
	return (pt < 64 || pt >= 96) && data[0]>>6 == 2
}

// waitSender 等慢读目标释放积压时不持有收流锁，允许关源或停止发送唤醒当前协程。
func (p *Process) waitSender() bool {
	p.mu.Lock()
	mux := p.muxer
	p.mu.Unlock()
	return mux == nil || mux.WaitSender(p.stop)
}

// InputRTP 输入一个 RTP 包（不含 TCP 的长度前缀）。udp 表示传输方式，sock 是这个连接的两端地址。
// 返回的错误表示连接应该断开：推流鉴权被拒绝时，之后每个包都返回鉴权错误。
// 不是 RTP 包时丢弃，返回 errNotRTP 但不应断开。
// 允许超长：解除限速后必须在同一把锁内核对连接、更新包统计并送交解码，防止关源插到中间。
func (p *Process) InputRTP(udp bool, sock media.SockInfo, data []byte) error {
	if !isRTP(data) {
		p.psHistory.block()
		slog.Warn("Not rtp packet", "stream", p.info.Stream)
		return errNotRTP
	}
	if !p.waitSender() {
		return ErrShutdown
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrShutdown
	}
	if p.authErr != "" {
		return errors.New(p.authErr)
	}
	if p.sock == nil || *p.sock != sock {
		first := p.sock == nil
		if !first {
			p.psHistory.block()
		}
		s := sock
		p.sock = &s
		if first {
			p.cacheStart = p.env.now()
			p.emitOnPublish()
		}
	}
	if p.trafficCounter == nil {
		p.trafficCounter = p.env.Registry.OpenTraffic(p.info)
	}
	p.trafficCounter.In(len(data))
	p.totalBytes += uint64(len(data))
	p.dumpPacket(data)
	if p.gb == nil {
		p.info.Protocol = "tcp"
		if udp {
			p.info.Protocol = "udp"
			// UDP 不开启冷历史，但独立验证 PS 时间戳的首零点。
			p.psHistory.disableReplay()
		}
		p.gb = newGBProcess(p.info.Stream, p, p.env.factory(), p.cfg, p.env.now, &p.psHistory)
	}
	if len(data) >= rtpHeaderMin {
		seq := uint16(data[2])<<8 | uint16(data[3])
		stamp := uint32(data[4])<<24 | uint32(data[5])<<16 | uint32(data[6])<<8 | uint32(data[7])
		p.recv.OnRTP(seq, stamp, 0, psSampleRate, len(data))
	}
	return p.dispatch(data)
}

// dispatch 把 RTP 包交给解码链。流已经建立、有输出但没人观看、也没开 dump 时直接丢弃，省掉解码；
// 一个输出都没有（没开对应的转协议开关，或这种输出还没有实现）时没有「不需要数据」的说法，
// 照常解码，保证轨道和流注册完整。
func (p *Process) dispatch(data []byte) error {
	if p.muxer != nil && p.muxer.HasOutputs() && !p.muxer.IsEnabled() && p.cfg.dumpDir == "" && !p.keepPSHistory() {
		p.lastFrame = p.env.now()
		return nil
	}
	return p.gb.inputRTP(data)
}

// dumpPacket 把原始 RTP 包写进 .rtp 文件，格式是 2 字节大端长度加包体。
func (p *Process) dumpPacket(data []byte) {
	if p.dumpRTP == nil {
		return
	}
	buf := append([]byte{byte(len(data) >> 8), byte(len(data))}, data...)
	if _, err := p.dumpRTP.Write(buf); err != nil {
		slog.Warn("写 .rtp dump 文件失败", "err", err)
	}
}

// emitOnPublish 在第一个包到来时异步做推流鉴权：鉴权期间帧缓存在 cached 里，
// 放行后用返回的转协议选项创建 Muxer 并补发缓存；拒绝则记录原因，之后的包全部被拒。
// 没有配置 Hook 时直接按默认选项放行。
func (p *Process) emitOnPublish() {
	info, sock := p.info, *p.sock
	go func() {
		opt := media.NewProtocolOption(p.env.Config.Snapshot())
		var err error
		if p.env.Hooks != nil {
			opt, err = p.env.Hooks.Publish(context.Background(), info, media.OriginRTPPush,
				hook.Session{IP: sock.PeerIP, Port: int(sock.PeerPort), ID: info.Stream})
		}
		p.onAuth(opt, err)
	}()
}

// onAuth 处理鉴权结果。
func (p *Process) onAuth(opt media.ProtocolOption, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	if err != nil {
		p.authErr = err.Error()
		slog.Warn("禁止RTP推流", "stream", p.info.Stream, "err", p.authErr)
		return
	}
	p.muxer = p.env.Registry.NewMuxer(p.info.MediaTuple, opt, p.env.Outputs, p.env.muxerConfig(), p.muxerEvents(opt))
	p.muxer.SetOrigin(&origin{p: p, mux: p.muxer})
	switch p.onlyTrack {
	case TrackOnlyAudio:
		p.muxer.Sink().SetOnlyAudio()
	case TrackOnlyVideo:
		p.muxer.Sink().SetEnableAudio(false)
	}
	for _, f := range p.cached {
		f()
	}
	p.cached = nil
	slog.Info("允许RTP推流", "stream", p.info.Stream)
}

// muxerEvents 是 Muxer 的事件接线：全部轨道就绪时登记流，无人观看时问 Hook，需要关闭整条流时移除对象。
func (p *Process) muxerEvents(opt media.ProtocolOption) media.MuxerEvents {
	return media.MuxerEvents{
		AllTrackReady: func([]media.Track) { p.registerSources(opt) },
		NoneReader:    func() { p.onNoneReader(opt.AutoClose) },
		CloseSource:   func() bool { p.detach(ErrShutdown); return true },
		OnSendRtpStopped: func(t media.MediaTuple, ssrc, msg string, code int) {
			if p.env.Hooks == nil {
				return
			}
			p.env.Hooks.SendRtpStopped(context.Background(), t, ssrc, media.OriginRTPPush, p.info.URL(), msg, code)
		},
	}
}

// onNoneReader 无人观看时广播 on_stream_none_reader，Hook 回复要关闭就移除对象。
func (p *Process) onNoneReader(autoClose bool) {
	if p.env.Hooks == nil {
		return
	}
	t := p.info.MediaTuple
	src := p.env.Registry.FindAny(t.Vhost, t.App, t.Stream)
	if src == nil {
		return
	}
	mux, err := media.MuxerFromSource(src)
	if err == nil && mux.Origin() == p.muxer.Origin() && p.env.Hooks.StreamNoneReader(context.Background(), src, autoClose) {
		p.detach(ErrShutdown)
	}
}

// registerSources 全部轨道就绪后，按开启的转协议类型为每种协议登记一路流，来源都指向本对象。
// 同名的流已经存在时（别的推流者占着）只告警，不抢占。
func (p *Process) registerSources(opt media.ProtocolOption) {
	for _, schema := range outputSchemas(opt) {
		// RTSP、RTMP 在首包写出、HLS 在首片写出后自行登记，不能提前用空壳占用同一个名字。
		if schema == media.SchemaRTSP && p.env.Outputs[media.OutputRTSP] != nil ||
			schema == media.SchemaRTMP && p.env.Outputs[media.OutputRTMP] != nil ||
			schema == media.SchemaHLS && p.env.Outputs[media.OutputHLS] != nil ||
			schema == media.SchemaHLSFMP4 && p.env.Outputs[media.OutputHLSFMP4] != nil {
			continue
		}
		src := media.NewSource(schema, p.info.MediaTuple, p.env.Config.Snapshot().Bool("general.enableVhost"), p.env.Clock)
		src.SetOrigin(p.muxer.Origin())
		if err := p.env.Registry.Register(src); err != nil {
			slog.Warn("登记流失败", "schema", schema, "stream", p.info.Stream, "err", err)
			continue
		}
		p.srcMu.Lock()
		p.sources = append(p.sources, src)
		p.srcMu.Unlock()
	}
}

// AddTrack 实现 frameSink：Muxer 还没建好（鉴权中）时先缓存。
func (p *Process) AddTrack(t media.Track) bool {
	if p.muxer != nil {
		return p.muxer.Sink().AddTrack(t)
	}
	p.cached = append(p.cached, func() { p.muxer.Sink().AddTrack(t) })
	return true
}

// AddTrackCompleted 实现 frameSink：轨道加完。
func (p *Process) AddTrackCompleted() {
	do := func() {
		if err := p.muxer.Sink().AddTrackCompleted(); err != nil {
			slog.Warn("轨道加完失败", "stream", p.info.Stream, "err", err)
		}
	}
	if p.muxer != nil {
		do()
		return
	}
	p.cached = append(p.cached, do)
}

// InputFrame 实现 frameSink：记录最新时间戳并写 .video dump；Muxer 建好后直接输入，
// 之前的帧缓存起来，但缓存超过 10 秒（Hook 响应太慢）就丢弃，防止撑爆内存。
func (p *Process) InputFrame(f media.Frame) bool {
	p.dts = f.DTS
	if p.dumpVideo != nil && f.Codec.TrackType() == media.TrackVideo {
		if _, err := p.dumpVideo.Write(f.AnnexBData()); err != nil {
			slog.Warn("写 .video dump 文件失败", "err", err)
		}
	}
	if p.muxer != nil {
		p.lastFrame = p.env.now()
		ok, err := p.muxer.Sink().InputFrame(f)
		return ok && err == nil
	}
	if p.env.now().Sub(p.cacheStart) > maxCachedFrame {
		slog.Warn("缓存的帧太多，on_publish 响应太慢", "stream", p.info.Stream)
		return false
	}
	p.cached = append(p.cached, func() {
		p.lastFrame = p.env.now()
		if _, err := p.muxer.Sink().InputFrame(f); err != nil {
			slog.Debug("补发缓存帧失败", "err", err)
		}
	})
	return true
}

// Flush 把解码链里缓存的帧输出。
func (p *Process) Flush() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gb != nil {
		p.gb.flush()
	}
}

// RTCPReceiverReport 生成要发给发送端的 RTCP RR 包；rtcpSSRC 是我们自己的标识。
func (p *Process) RTCPReceiverReport(rtcpSSRC, rtpSSRC uint32) []byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.recv.CreateRR(rtcpSSRC, rtpSSRC)
}

// OnRTCP 处理发送端发来的 RTCP 包（SR 等），用来计算 RR 里的往返延迟。
func (p *Process) OnRTCP(data []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, pkt := range rtp.ParseRTCP(data) {
		p.recv.OnRTCP(pkt)
	}
}

// LossRate 返回最近一个统计区间的丢包率（百分比），没有数据时是 -1。
func (p *Process) LossRate() float32 {
	p.mu.Lock()
	defer p.mu.Unlock()
	expected := p.recv.ExpectedInterval()
	if expected == 0 {
		return -1
	}
	// 官方 RtpProcess 在转成浮点数前先用整数计算百分比。
	return float32(p.recv.LostInterval() * 100 / expected)
}

// SockInfo 返回当前连接的两端地址，没收到过包时返回 nil。
func (p *Process) SockInfo() *media.SockInfo {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sock == nil {
		return nil
	}
	s := *p.sock
	return &s
}

// cancelInput 在等待网络协程前解除收流暂停。服务关闭和单独释放处理对象都可能调用它。
func (p *Process) cancelInput() {
	p.psHistory.block()
	p.stopOnce.Do(func() { close(p.stop) })
}

// Close 结束收流：停止超时检测，注销登记的流，关闭 Muxer 和 dump 文件，
// 流量达到 general.flowThreshold 时发 on_flow_report。可以重复调用。
func (p *Process) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.trafficCounter.Close()
	p.psHistory.block()
	p.cancelInput()
	muxer, gb := p.muxer, p.gb
	total, sock := p.totalBytes, p.sock
	duration := uint64(max(p.env.now().Sub(p.created)-p.env.now().Sub(p.lastFrame), 0) / time.Second)
	p.mu.Unlock()
	p.unregisterSources()
	if muxer != nil {
		muxer.Close()
	}
	p.mu.Lock()
	if gb != nil {
		gb.close()
	}
	p.closeDumps()
	p.mu.Unlock()
	p.flowReport(total, duration, sock)
}

// unregisterSources 注销本对象登记过的所有流。
func (p *Process) unregisterSources() {
	p.srcMu.Lock()
	srcs := p.sources
	p.sources = nil
	p.srcMu.Unlock()
	for _, s := range srcs {
		s.Unregister()
	}
}

// closeDumps 关闭 dump 文件。
func (p *Process) closeDumps() {
	for _, f := range []*os.File{p.dumpRTP, p.dumpVideo} {
		if f == nil {
			continue
		}
		if err := f.Close(); err != nil {
			slog.Debug("关闭 dump 文件失败", "err", err)
		}
	}
	p.dumpRTP, p.dumpVideo = nil, nil
}

// flowReport 流量达到阈值时发 on_flow_report，推流端的 player 字段为 false。
func (p *Process) flowReport(total, duration uint64, sock *media.SockInfo) {
	h := p.env.Hooks
	if h == nil || !h.FlowThresholdReached(total) {
		return
	}
	s := hook.Session{ID: p.info.Stream}
	if sock != nil {
		s.IP, s.Port = sock.PeerIP, int(sock.PeerPort)
	}
	h.FlowReport(context.Background(), p.info, s, total, duration, false)
}

// origin 是流的来源：本收流处理对象。实现 media.Origin 以及丢包率、总观看数之外的可选接口。
type origin struct {
	p   *Process
	mux *media.Muxer
}

// Type 返回来源类型 rtp_push。
func (o *origin) Type() media.OriginType { return media.OriginRTPPush }

// URL 返回 rtp://vhost/app/stream。
func (o *origin) URL() string { return o.p.info.URL() }

// Sock 返回推流端的连接信息；标识符是流名，和官方一致。
func (o *origin) Sock() *media.SockInfo {
	s := o.p.SockInfo()
	if s == nil {
		return nil
	}
	s.Identifier = o.p.info.Stream
	return s
}

// Close 关闭这路流：通知上层移除对象，返回 true。
func (o *origin) Close() bool {
	o.p.detach(ErrShutdown)
	return true
}

// LossRate 返回丢包率，实现 media.LossRater。
func (o *origin) LossRate(media.TrackType) float32 { return o.p.LossRate() }

// Muxer 在鉴权放行时固定下来。读者变化可能发生在写帧途中，不能再取收流锁。
func (o *origin) Muxer() *media.Muxer { return o.mux }

// TotalReaders 返回各协议加起来的观看人数，实现 media.TotalReaderCounter；官方版每个协议的流都汇总到同一个 Muxer。
func (o *origin) TotalReaders() int {
	if m := o.Muxer(); m != nil {
		return m.TotalReaders()
	}
	return 0
}

// OnReaderChanged 在某个协议的观看人数变化时调用，实现 media.ReaderObserver：交给 Muxer 汇总，
// 全部协议都没人观看时由它处理无人观看。
func (o *origin) OnReaderChanged(src *media.Source, size int) {
	if m := o.Muxer(); m != nil {
		m.OnReaderChanged(src, size)
	}
}

// IsRecording 返回某种录制是否在进行，实现 media.RecordState。
func (o *origin) IsRecording(kind media.RecordKind) bool {
	m := o.Muxer()
	if m == nil {
		return false
	}
	if kind == media.RecordMP4 {
		return m.IsRecording(media.OutputMP4)
	}
	return m.IsRecording(media.OutputHLS)
}

// String 方便日志里打印。
func (p *Process) String() string { return fmt.Sprintf("rtp(%s)", p.info.ShortURL()) }
