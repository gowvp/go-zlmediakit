package rtpserver

import (
	"sync/atomic"

	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

const (
	psHistoryUnknown uint32 = iota
	psHistoryParsing
	psHistoryReady
	psHistoryBlocked
)

// psHistoryGuard 判断 PS 时钟与首播历史是否可信，不参与实时收流和丢包处理。
type psHistoryGuard struct {
	state          atomic.Uint32
	replayDisabled atomic.Bool
	retain         atomic.Bool
	havePacket     bool // 以下字段由 Process 收流锁保护。
	lastSeq        uint16
	lastSSRC       uint32
}

// begin 标记 PS 数据正在解析，期间输出可能还没有验证完整。
func (h *psHistoryGuard) begin() {
	for {
		old := h.state.Load()
		if old == psHistoryBlocked || old == psHistoryParsing {
			return
		}
		if h.state.CompareAndSwap(old, psHistoryParsing) {
			return
		}
	}
}

// finish 只有解析全过程没有异常才允许回放，不覆盖并发出现的永久禁用。
func (h *psHistoryGuard) finish() { h.state.CompareAndSwap(psHistoryParsing, psHistoryReady) }

// block 本次收流出现不确定性后永久停止冷历史回放，正常实时输出不受影响。
func (h *psHistoryGuard) block() { h.state.Store(psHistoryBlocked) }

// supports 已确认 PS 来源且未出现异常，允许输出挂接；解析中也可挂接。
func (h *psHistoryGuard) supports() bool {
	return !h.replayDisabled.Load() && h.validPS()
}

// validPS 独立确认 PS 时钟可信；UDP 不使用冷历史，但完整 PS 仍可提供真实时钟。
func (h *psHistoryGuard) validPS() bool {
	s := h.state.Load()
	return s == psHistoryParsing || s == psHistoryReady
}

// disableReplay 禁用冷历史，不影响完整 PS 时钟的验证。
func (h *psHistoryGuard) disableReplay() { h.replayDisabled.Store(true) }

// canReplay 仅在当前解析完成且没有历史异常时允许读取缓存。
func (h *psHistoryGuard) canReplay() bool {
	return !h.replayDisabled.Load() && h.state.Load() == psHistoryReady
}

// observe 检查进入排序器前的有效 RTP 包，跨时间戳也检查序号，uint16 自然支持回绕。
func (h *psHistoryGuard) observe(p *rtp.Packet) {
	seq, ssrc := p.Seq(), p.SSRC()
	if h.havePacket && (seq != h.lastSeq+1 || ssrc != h.lastSSRC) {
		h.block()
	}
	h.havePacket = true
	h.lastSeq, h.lastSSRC = seq, ssrc
}

// SupportsPSColdReplay 判断是否可以为此 PS 来源挂接按需历史回放，不获取收流锁。
func (o *origin) SupportsPSColdReplay() bool { return o.p.psHistory.supports() }

// SupportsPSRTSPZeroStamp 判断此来源的 PS 时钟可否用于 RTSP 零起点修正。
func (o *origin) SupportsPSRTSPZeroStamp() bool { return o.p.psHistory.validPS() }

// CanReplayPSHistory 判断当前缓存是否可安全重放，不获取收流锁。
func (o *origin) CanReplayPSHistory() bool { return o.p.psHistory.canReplay() }

// EnablePSColdHistory 表示合格的 RTMP 输出已经挂接，允许保留冷历史。
func (o *origin) EnablePSColdHistory() {
	if o.SupportsPSColdReplay() {
		o.p.psHistory.retain.Store(true)
	}
}

// keepPSHistory 只在已挂接的清洁 PS RTMP 按需模式保留冷历史所需的接收与解析。
func (p *Process) keepPSHistory() bool {
	if !p.psHistory.retain.Load() || !p.psHistory.supports() {
		return false
	}
	opt := p.muxer.Option()
	return opt.EnableRTMP && opt.RTMPDemand
}

// CanReplayPSRTSPHistory 只有已经挂接可靠PS冷历史并持续收流的来源才允许RTSP首位读者重放。
// 未启用持续保留时，Process.dispatch可能在无人期间跳过解码，旧历史不能用于冷启动。
func (o *origin) CanReplayPSRTSPHistory() bool {
	if o.mux == nil || !o.p.psHistory.retain.Load() || !o.CanReplayPSHistory() {
		return false
	}
	opt := o.mux.Option()
	return opt.EnableRTMP && opt.RTMPDemand
}
