package rtmpmedia

import "github.com/gowvp/go-zlmediakit/internal/media"

// maxMergeCache 是视频合并缓存的帧数上限，与官方 FrameMerger 默认一致。
const maxMergeCache = 100

// nalMerger 按 mp4_nal_size 规则合并同 DTS 的 H.264/H.265 帧再输出一个 RTMP 视频负载。
type nalMerger struct {
	cache      []media.Frame
	decodable  bool
	headerSize int // FLV 视频头在最终包体中预留，避免第二次全 AU 复制。
	onFlush    func(dts, pts uint64, payload []byte, key bool)
}

// flush 输出缓存里合并后的 NAL 列表并清空。
func (m *nalMerger) flush() {
	if len(m.cache) == 0 || m.onFlush == nil {
		m.cache = nil
		m.decodable = false
		return
	}
	back := m.cache[len(m.cache)-1]
	size := m.headerSize
	for _, f := range m.cache {
		if f.Prefix >= 0 && f.Prefix <= f.Size() {
			size += 4 + f.Size() - f.Prefix
		} else {
			size += 4 // 保持非法前缀原有空 NAL 的编码。
		}
	}
	buf := make([]byte, m.headerSize, size)
	key := false
	for _, f := range m.cache {
		nal := f.Payload()
		l := len(nal)
		buf = append(buf, byte(l>>24), byte(l>>16), byte(l>>8), byte(l))
		buf = append(buf, nal...)
		if f.IsKey() {
			key = true
		}
	}
	pts := back.PTS
	m.onFlush(back.DTS, pts, buf, key)
	m.cache = nil
	m.decodable = false
}

// input 喂入一帧；frame 为 nil 时只 flush。非 H.264/H.265 直接回调单帧负载。
func (m *nalMerger) input(f *media.Frame, headerSize int, cb func(dts, pts uint64, payload []byte, key bool)) {
	m.headerSize = headerSize
	if f != nil && f.Codec != media.CodecH264 && f.Codec != media.CodecH265 {
		payload := f.Payload()
		pts := f.PTS
		if pts == 0 {
			pts = f.DTS
		}
		body := make([]byte, headerSize+len(payload))
		copy(body[headerSize:], payload)
		cb(f.DTS, pts, body, f.IsKey())
		return
	}
	m.onFlush = cb
	if m.shouldFlush(f) {
		m.flush()
	}
	if f == nil {
		return
	}
	if frameDecodable(*f) {
		m.decodable = true
	}
	m.cache = append(m.cache, *f)
}

// shouldFlush 判断是否需要先输出已有缓存。
func (m *nalMerger) shouldFlush(f *media.Frame) bool {
	if len(m.cache) == 0 {
		return f == nil
	}
	if f == nil {
		return true
	}
	if !m.decodable {
		return len(m.cache) > maxMergeCache
	}
	last := m.cache[len(m.cache)-1]
	if last.DTS != f.DTS || frameDecodable(*f) || f.IsConfig() {
		return true
	}
	return len(m.cache) > maxMergeCache
}

// frameDecodable 判断帧是否可独立解码，规则与 media.Frame 内部 decodeAble 一致。
func frameDecodable(f media.Frame) bool {
	p := f.Payload()
	if len(p) < 2 {
		return f.IsKey()
	}
	switch f.Codec {
	case media.CodecH264:
		t := int(p[0] & 0x1F)
		return t >= 1 && t <= 5 && p[1]&0x80 != 0
	case media.CodecH265:
		if len(p) < 3 {
			return false
		}
		t := int(p[0]>>1) & 0x3F
		return t >= 0 && t <= 23 && p[2]&0x80 != 0
	default:
		return true
	}
}

// framePTS 在 PTS 为 0 时返回 DTS。
func framePTS(f media.Frame) uint64 {
	if f.PTS != 0 {
		return f.PTS
	}
	return f.DTS
}

// videoHeaderSize 返回传统 FLV 视频头或 Enhanced FourCC 视频头所占字节。
func videoHeaderSize(enhanced bool) int {
	if enhanced {
		return 8
	}
	return 5
}

// writeVideoBodyHeader 使用预留空间写头，不复制后面的完整 AVCC/HVCC 数据。
func writeVideoBodyHeader(body []byte, enhanced bool, codec byte, fourcc uint32, cts int32, key bool) {
	ft := byte(2)
	if key {
		ft = rtmpFrameTypeKey
	}
	if enhanced {
		body[0] = 0x80 | ft<<4 | rtmpPktCoded
		body[1], body[2], body[3], body[4] = byte(fourcc>>24), byte(fourcc>>16), byte(fourcc>>8), byte(fourcc)
		copy(body[5:8], writeCTS24(cts))
		return
	}
	body[0], body[1] = ft<<4|codec, rtmpH264NALU
	copy(body[2:5], writeCTS24(cts))
}
