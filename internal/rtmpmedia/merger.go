package rtmpmedia

import (
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// maxMergeCache 是视频合并缓存的帧数上限，与官方 FrameMerger 默认一致。
const maxMergeCache = 100

// nalMerger 按 mp4_nal_size 规则合并同 DTS 的 H.264/H.265 帧再输出一个 RTMP 视频负载。
type nalMerger struct {
	cache      []media.Frame
	decodable  bool
	headerSize int // FLV 视频头在最终包体中预留，避免第二次全 AU 复制。
	onFlush    func(dts, pts uint64, body videoBody, key bool)
	segmented  bool
}

// videoBody 是平铺包体或只读分段包体；header 总是可写的独占FLV头。
type videoBody struct {
	header []byte
	spans  [][]byte
}

// packet 在填写FLV头后生成原有或按需物化的派生RTMP包。
func (b videoBody) packet(ts uint32) *rtmp.Packet {
	if b.spans != nil {
		return rtmp.NewSegmentedVideoPacket(b.spans, ts)
	}
	return rtmp.NewForwardedPacket(rtmp.TypeVideo, b.header, ts)
}

// segmentBody 仅生成FLV头和AVCC长度，NAL借用原RTP分片或已物化的不可变数据。
func segmentBody(frames []media.Frame, headerSize int) videoBody {
	headers := make([]byte, headerSize+6*len(frames))
	spans := make([][]byte, 0, 1+3*len(frames))
	spans = append(spans, headers[:headerSize])
	pos := headerSize
	for _, f := range frames {
		l := f.PayloadLen()
		headers[pos], headers[pos+1], headers[pos+2], headers[pos+3] = byte(l>>24), byte(l>>16), byte(l>>8), byte(l)
		spans = append(spans, headers[pos:pos+4])
		spans = f.AppendPayloadSpans(spans, headers[pos+4:pos+6])
		pos += 6
	}
	return videoBody{header: headers[:headerSize], spans: spans}
}

// flush 输出缓存里合并后的 NAL 列表并清空。
func (m *nalMerger) flush() {
	if len(m.cache) == 0 || m.onFlush == nil {
		m.cache = nil
		m.decodable = false
		return
	}
	back := m.cache[len(m.cache)-1]
	key := false
	for _, f := range m.cache {
		key = key || f.IsKey()
	}
	var body videoBody
	if m.segmented {
		body = segmentBody(m.cache, m.headerSize)
	} else {
		body = flatBody(m.cache, m.headerSize)
	}
	m.onFlush(back.DTS, back.PTS, body, key)
	m.cache = nil
	m.decodable = false
}

// flatBody 保留非派生和既有消费者的一次精确分配路径。
func flatBody(frames []media.Frame, headerSize int) videoBody {
	size := headerSize
	for _, f := range frames {
		size += 4 + f.PayloadLen()
	}
	buf := make([]byte, headerSize, size)
	for _, f := range frames {
		l := f.PayloadLen()
		buf = append(buf, byte(l>>24), byte(l>>16), byte(l>>8), byte(l))
		buf = f.AppendPayload(buf)
	}
	return videoBody{header: buf}
}

// input 喂入一帧；frame 为 nil 时只 flush。非 H.264/H.265 直接回调单帧负载。
func (m *nalMerger) input(f *media.Frame, headerSize int, segmented bool, cb func(dts, pts uint64, body videoBody, key bool)) {
	m.headerSize = headerSize
	m.segmented = segmented
	if f != nil && f.Codec != media.CodecH264 && f.Codec != media.CodecH265 {
		payload := f.Payload()
		pts := f.PTS
		if pts == 0 {
			pts = f.DTS
		}
		body := make([]byte, headerSize+len(payload))
		copy(body[headerSize:], payload)
		cb(f.DTS, pts, videoBody{header: body}, f.IsKey())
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
	// 保留原有短帧回退规则，其余只看现有NAL预览，不触发连续载荷物化。
	if f.PayloadLen() < 2 {
		return f.IsKey()
	}
	return f.Decodable()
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
