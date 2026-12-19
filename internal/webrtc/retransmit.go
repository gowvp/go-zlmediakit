package webrtc

import (
	"encoding/binary"
	"sync"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
)

// cacheCheckPackets 沿用官方 NackList 每发送一百包检查一次媒体跨度的频率。
const cacheCheckPackets = 100

// retransmitLimit 只约束重发出口，包内容、重传序号和 RTX 仍由 Pion 管理。
type retransmitLimit struct {
	interceptor.NoOp
	size, ms uint32
}

// NewInterceptor 只共享只读配置，媒体时钟和包序号在每条发送轨道上独立维护。
func (l *retransmitLimit) NewInterceptor(string) (interceptor.Interceptor, error) { return l, nil }

// BindLocalStream 放在 NACK 响应器和网络出口之间，让重发包也经过范围检查。
// 与官方发送缓存相同，限制依据媒体时间跨度，不能因源暂时停帧而使整个缓存过期。
func (l *retransmitLimit) BindLocalStream(info *interceptor.StreamInfo, out interceptor.RTPWriter) interceptor.RTPWriter {
	var window sendWindow
	return interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, a interceptor.Attributes) (int, error) {
		seq := h.SequenceNumber
		rtx := h.SSRC != info.SSRC
		if rtx && len(p) >= 2 {
			seq = binary.BigEndian.Uint16(p)
		}
		if window.expired(seq, h.Timestamp, rtx, l, info.ClockRate) {
			return len(p), nil
		}
		return out.Write(h, p, a)
	})
}

// sendWindow 只记录顺序发送的进度，避免为了判断过期再保留一份媒体包。
type sendWindow struct {
	mu      sync.Mutex
	sent    uint64
	last    uint16
	checked uint32
}

// expired 用有符号差值处理短窗口内的序号和时间戳回绕。首次发送序号连续，重发不能推进窗口。
func (w *sendWindow) expired(seq uint16, stamp uint32, rtx bool, limit *retransmitLimit, clockRate uint32) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !rtx && (w.sent == 0 || int16(seq-w.last) > 0) {
		w.last = seq
		w.sent++
		if w.sent%cacheCheckPackets == 0 {
			w.checked = stamp
		}
		return false
	}
	distance := uint32(w.last - seq)
	if distance >= limit.size {
		return true
	}
	// 官方计算时长时至少保留最近两个包；时钟回退不能当作正向的巨大跨度。
	if distance < 2 || w.sent < cacheCheckPackets || clockRate == 0 {
		return false
	}
	elapsed := int32(w.checked - stamp)
	return elapsed > 0 && uint64(elapsed)*1000 >= uint64(limit.ms)*uint64(clockRate)
}
