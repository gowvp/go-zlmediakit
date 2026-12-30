package media

import "sync"

// publishedVideoFrame 把惰性缓存与已经不可变的源帧放在同一次分配中，生命周期跟随 GOP、订阅队列及编码器。
type publishedVideoFrame struct {
	frame Frame
	memo  rtcPayloadMemo
}

// rtcPayloadMemo 只记住首个实际使用的分片规格，其他规格走会话自己的旧打包器，不形成无界缓存。
type rtcPayloadMemo struct {
	once     sync.Once
	origin   *Frame
	mtu      int
	stapA    bool
	payloads [][]byte
}

// newFrameRef 为 H26x 帧附上可懒加载的只读 RTP 载荷缓存，不提前打包、不改变引用队列大小。
func newFrameRef(f Frame) FrameRef {
	f.rtcPayloadMemo = nil
	if f.Codec != CodecH264 && f.Codec != CodecH265 {
		return FrameRef{frame: &f}
	}
	p := &publishedVideoFrame{frame: f}
	p.memo.origin = &p.frame
	p.frame.rtcPayloadMemo = &p.memo
	return FrameRef{frame: &p.frame}
}

// samePayload 确认帧副本仍然引用原始NAL。消费端若替换数据或前缀，不能误用源帧的缓存。
func (m *rtcPayloadMemo) samePayload(f Frame) bool {
	o := m.origin
	if f.Codec != o.Codec || f.fragmented != o.fragmented || f.Prefix != o.Prefix || len(f.Data) != len(o.Data) {
		return false
	}
	return len(f.Data) == 0 || &f.Data[0] == &o.Data[0]
}

// SharedRTCPayloads 用指定规格缓存一份不可变的RTP负载，不包含任何与观众有关的头部或打包状态。
// build 必须仅按NAL内容和规格分片；返回 false 表示不匹配或未由媒体帧环分发，调用方应沿用原路径。
func (f Frame) SharedRTCPayloads(mtu int, stapA bool, build func() [][]byte) ([][]byte, bool) {
	m := f.rtcPayloadMemo
	if m == nil || !m.samePayload(f) {
		return nil, false
	}
	m.once.Do(func() {
		m.mtu, m.stapA = mtu, stapA
		m.payloads = build()
	})
	if m.mtu != mtu || m.stapA != stapA {
		return nil, false
	}
	return m.payloads, true
}
