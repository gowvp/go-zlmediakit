package hls

import "github.com/gowvp/go-zlmediakit/internal/media"

// maxMergeCache 是合并缓存最多容纳的帧数，超过就强制输出，防止缓存无限增长（官方 kMaxFrameCacheSize）。
const maxMergeCache = 100

// startCode4 是给没有起始码的 NAL 补上的四字节起始码。
var startCode4 = []byte{0, 0, 0, 1}

// mergedFrame 是合并后的一帧：Annex-B 格式的数据，时间戳取缓存里最后一个 NAL 的，key 表示含关键帧。
type mergedFrame struct {
	dts, pts uint64
	data     []byte
	key      bool
}

// frameMerger 把视频的多个 NAL（AUD、SPS、PPS、SEI、IDR 切片……）合成 TS 里的一个访问单元：
// 时间戳相同的 NAL 放一起，遇到新的可解码帧、配置帧或时间戳变化就输出前面缓存的内容。
// 规则对应官方 FrameMerger 的 h264_prefix 模式：自带起始码的 NAL 原样拼接，没有的补四字节起始码。
// 它不是并发安全的，由所在的 mpegMuxer 串行调用。
type frameMerger struct {
	cache      []media.Frame
	haveDecode bool
}

// input 放入一帧，返回因它到来而需要输出的上一个访问单元（没有则返回 nil）。
// 缓存里直接引用 f.Data，调用方在 input 返回后不能再改它。
func (m *frameMerger) input(f media.Frame) *mergedFrame {
	var out *mergedFrame
	if m.willFlush(&f) {
		out = m.flush()
	}
	if f.Decodable() {
		m.haveDecode = true
	}
	m.cache = append(m.cache, f)
	return out
}

// willFlush 判断收到新帧 f 之前是否要先输出缓存：缓存里没有能解码的帧时只在过长时输出；
// 否则时间戳变了、f 是新的可解码帧或配置帧都要输出。
func (m *frameMerger) willFlush(f *media.Frame) bool {
	if len(m.cache) == 0 {
		return false
	}
	if !m.haveDecode {
		return len(m.cache) > maxMergeCache
	}
	if m.cache[len(m.cache)-1].DTS != f.DTS || f.Decodable() || f.IsConfig() {
		return true
	}
	return len(m.cache) > maxMergeCache
}

// flush 把缓存合成一个访问单元并清空缓存；缓存为空返回 nil。
// 只有一个 NAL 时原样输出（不补起始码），和官方一致。
func (m *frameMerger) flush() *mergedFrame {
	if len(m.cache) == 0 {
		return nil
	}
	back := m.cache[len(m.cache)-1]
	out := &mergedFrame{dts: back.DTS, pts: back.PTS, key: back.IsKey()}
	if out.pts == 0 {
		out.pts = out.dts
	}
	if len(m.cache) == 1 {
		out.data = back.AnnexBData()
	} else {
		for _, f := range m.cache {
			if f.Prefix == 0 {
				out.data = append(out.data, startCode4...)
			}
			out.data = f.AppendAnnexB(out.data)
			out.key = out.key || f.IsKey()
		}
	}
	m.clear()
	return out
}

// clear 丢弃缓存里的帧。
func (m *frameMerger) clear() {
	m.cache = nil
	m.haveDecode = false
}
