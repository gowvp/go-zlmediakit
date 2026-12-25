package rtpserver

import (
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// 视频、PS 和 TS 在 RTP 里的时间戳基准时钟都是 90kHz。
const psSampleRate = 90000

// TS 包的固定长度和同步字节。
const (
	tsPacketSize = 188
	tsSyncByte   = 0x47
)

// ptMPEGTS 是 RTP 静态负载类型里的 MPEG-TS（RFC 3551 的 33）。
const ptMPEGTS = 33

// payloadAssembler 把同一个时间戳的 RTP 负载拼成一帧（官方 CommonRtpDecoder）：
// 时间戳变了、或者拼出来的数据超过上限，就把已拼好的输出，再开始新的一帧；
// 序号不连续说明丢了包，这一帧作废，直到下一个 marker 或新时间戳才重新开始拼。
type payloadAssembler struct {
	maxSize   int
	buf       []byte
	dts       uint64
	lastStamp uint32
	lastSeq   uint16
	drop      bool
	onFrame   func(dts uint64, data []byte)
}

// newPayloadAssembler 创建合帧器，onFrame 收到拼好的一帧（dts 单位毫秒）。
func newPayloadAssembler(maxSize int, onFrame func(dts uint64, data []byte)) *payloadAssembler {
	return &payloadAssembler{maxSize: maxSize, onFrame: onFrame}
}

// input 输入一个排好序的 RTP 包。
func (a *payloadAssembler) input(p *rtp.Packet) {
	payload := p.Payload()
	seq := p.Seq()
	if len(payload) == 0 {
		a.lastSeq = seq
		return
	}
	stamp := p.Stamp()
	if a.lastStamp != stamp || len(a.buf) > a.maxSize {
		a.flush()
		a.dts = p.NtpStamp
		a.lastStamp = stamp
		a.drop = false
	} else if a.lastSeq != 0 && a.lastSeq+1 != seq {
		slog.Warn("rtp丢包", "last", a.lastSeq, "seq", seq)
		a.drop = true
		a.buf = a.buf[:0]
	}
	if !a.drop {
		a.buf = append(a.buf, payload...)
	}
	a.lastSeq = seq
	if a.drop && p.Mark() {
		a.drop = false
	}
}

// flush 输出已经拼好的一帧；没有数据时什么也不做。
func (a *payloadAssembler) flush() {
	if len(a.buf) == 0 {
		return
	}
	data := a.buf
	a.buf = nil
	a.onFrame(a.dts, data)
}

// gbProcess 是收流的解码链（官方 GB28181Process）：按 payload type 建立接收轨道，
// 排好序的 RTP 负载拼成帧，再按内容判断是 TS 还是 PS，交给对应的解码器。
// 只有 PS 和 TS 负载；h264_pt、h265_pt、opus_pt 以及 0~95 的静态类型是直接承载编码的负载，
// 需要对应的 RTP 解包器，当前不接收（收到时只告警一次），已登记在 docs/deviations.md。
type gbProcess struct {
	sink    frameSink
	factory *media.Factory
	cfg     processConfig
	now     func() time.Time
	stream  string
	history *psHistoryGuard

	receivers map[uint8]*ptReceiver
	ps        *psDecoder
	ts        *tsDecoder
	dump      *os.File
	warned    map[uint8]bool
}

// processConfig 是收流处理用到的配置快照。
type processConfig struct {
	h264PT, h265PT, opusPT uint32
	maxSizeKB              uint32
	mergeFrame             bool
	dumpDir                string
}

// loadProcessConfig 从配置里读出收流处理参数，键名和官方一致。
func loadProcessConfig(cfg *config.Config) processConfig {
	snap := cfg.Snapshot()
	return processConfig{
		h264PT:     snap.Uint32("rtp_proxy.h264_pt"),
		h265PT:     snap.Uint32("rtp_proxy.h265_pt"),
		opusPT:     snap.Uint32("rtp_proxy.opus_pt"),
		maxSizeKB:  snap.Uint32("rtp.rtpMaxSize"),
		mergeFrame: snap.Bool("rtp_proxy.merge_frame"),
		dumpDir:    snap.Get("rtp_proxy.dumpDir"),
	}
}

// ptReceiver 是某个 payload type 的接收轨道，负载在 OnSorted 里拼帧。
type ptReceiver struct {
	track     *rtp.Track
	assembler *payloadAssembler
}

// newGBProcess 创建解码链。
func newGBProcess(stream string, sink frameSink, factory *media.Factory, cfg processConfig, now func() time.Time, history *psHistoryGuard) *gbProcess {
	return &gbProcess{
		stream: stream, sink: sink, factory: factory, cfg: cfg, now: now, history: history,
		receivers: map[uint8]*ptReceiver{}, warned: map[uint8]bool{},
	}
}

// inputRTP 输入一个 RTP 包（不带长度前缀）。报文本身非法时返回 rtp.ErrBadRTP，被忽略的包返回 nil。
func (g *gbProcess) inputRTP(data []byte) error {
	pt := data[1] & 0x7F
	r := g.receivers[pt]
	if r == nil {
		if r = g.newReceiver(pt); r == nil {
			g.history.block()
			return nil
		}
		if len(g.receivers) > 0 {
			g.history.block()
		}
		g.receivers[pt] = r
	}
	packet, err := r.track.Input(media.TrackVideo, psSampleRate, data)
	if err != nil || packet == nil {
		g.history.block()
	}
	return err
}

// newReceiver 按 payload type 建接收轨道；直接承载编码的类型返回 nil。
func (g *gbProcess) newReceiver(pt uint8) *ptReceiver {
	if g.isDirectPayload(pt) {
		if !g.warned[pt] {
			g.warned[pt] = true
			slog.Warn("不支持直接承载编码的 RTP 负载，已忽略", "pt", pt, "stream", g.stream)
		}
		return nil
	}
	r := &ptReceiver{track: rtp.NewTrack(g.cfg.maxSizeKB, g.now)}
	r.track.SetNtpStamp(0, 0) // GB28181 推流不带 NTP，时间戳直接按 90kHz 换算
	r.assembler = newPayloadAssembler(maxPS, g.onFrame)
	// TCP 源在进入排序前就检查连续性，不允许等待缺口期间回放历史。
	// 保守拒绝已重排的历史，不影响原有排序和实时媒体。
	r.track.OnBeforeSort = g.history.observe
	r.track.OnSorted = r.assembler.input
	g.openDump()
	return r
}

// staticCodecPT 是官方 RTP 静态负载表里有对应编码（且不是 TS）的类型：
// PCMU、G723、PCMA、G722、MP3、G728、G729、JPEG、MPEG-2 视频。
var staticCodecPT = []uint8{0, 4, 8, 9, 14, 15, 18, 26, 32}

// isDirectPayload 判断是不是直接承载编码的负载；其余类型一律当 PS 或 TS 处理，和官方一致。
func (g *gbProcess) isDirectPayload(pt uint8) bool {
	if slices.Contains(staticCodecPT, pt) {
		return true
	}
	v := uint32(pt)
	return v == g.cfg.opusPT || v == g.cfg.h265PT || v == g.cfg.h264PT
}

// openDump 在 rtp_proxy.dumpDir 非空时打开 <stream>.mpeg，把拼好的 PS/TS 数据原样落盘，方便排查。
func (g *gbProcess) openDump() {
	if g.cfg.dumpDir == "" || g.dump != nil {
		return
	}
	f, err := os.Create(filepath.Join(g.cfg.dumpDir, g.stream+".mpeg"))
	if err != nil {
		slog.Warn("创建 dump 文件失败", "err", err)
		return
	}
	g.dump = f
}

// onFrame 收到拼好的 PS/TS 数据：第一次时按内容判断类型并创建解码器，之后一律交给它。
func (g *gbProcess) onFrame(_ uint64, data []byte) {
	if g.dump != nil {
		if _, err := g.dump.Write(data); err != nil {
			slog.Warn("写 dump 文件失败", "err", err)
		}
	}
	if g.ps == nil && g.ts == nil {
		if len(data)%tsPacketSize == 0 && data[0] == tsSyncByte {
			slog.Info("判定为 TS 负载", "stream", g.stream)
			g.history.block()
			g.ts = newTSDecoder(g.sink, g.factory)
		} else {
			slog.Info("判定为 PS 负载", "stream", g.stream)
			g.ps = newPSDecoder(g.sink, g.factory, g.cfg.mergeFrame, g.history)
		}
	}
	if g.ts != nil {
		g.ts.input(data)
		return
	}
	g.ps.input(data)
}

// flush 把解码器里缓存的帧输出（一路流停止或鉴权完成补发时调用）。
func (g *gbProcess) flush() {
	if g.ps != nil {
		g.ps.flush()
	}
	if g.ts != nil {
		g.ts.drain()
	}
}

// close 释放资源：停掉 TS 解码协程、关闭 dump 文件。
func (g *gbProcess) close() {
	if g.ts != nil {
		g.ts.close()
	}
	if g.dump != nil {
		if err := g.dump.Close(); err != nil {
			slog.Debug("关闭 dump 文件失败", "err", err)
		}
		g.dump = nil
	}
}
