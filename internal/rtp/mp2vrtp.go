package rtp

import "github.com/gowvp/go-zlmediakit/internal/media"

const (
	// RFC 2250 视频头和可选扩展各占四字节，T 位表示附带扩展头。
	mp2vHeader    = 4
	mp2vExtension = 0x04
	// 限制缺少帧尾标记的恶意流，单帧缓存上限与 JPEG 相同。
	mp2vMaxFrame = 16 << 20
)

// MP2VDecoder 按轨道保存分片与解码时钟，避免重连或并发发布混用数据。零值可以直接使用。
type MP2VDecoder struct {
	data             []byte
	pts              uint64
	stamp            uint32
	next             uint16
	seen, lost, drop bool
	clock            media.DtsGenerator
}

// Input 按时间戳和 marker 合帧。gortsplib 的 MPEG 视频接收器不支持带 T 位的扩展头。
func (d *MP2VDecoder) Input(p *Packet) []media.Frame {
	b := p.Payload()
	var frames []media.Frame
	// 先验证连续性，再按时间戳补交无 marker 的帧，否则丢失的尾片会被当作完整帧写入录像。
	if d.seen && p.Seq() != d.next {
		d.data, d.drop, d.lost = nil, true, true
	}
	d.seen, d.next = true, p.Seq()+1
	if p.NtpStamp != d.pts {
		// 部分发送端省略 marker，时间戳变化同样意味着上一帧结束。
		frames = d.flush(frames)
		d.pts, d.drop = p.NtpStamp, false
	}
	off := mp2vHeader
	if len(b) > 0 && b[0]&mp2vExtension != 0 {
		off += mp2vHeader
	}
	if len(b) <= off || len(b)-off > mp2vMaxFrame-len(d.data) {
		d.data, d.drop, d.lost = nil, true, true
	}
	if !d.drop {
		d.stamp = p.Stamp()
		d.data = append(d.data, b[off:]...)
		if p.Mark() {
			frames = d.flush(frames)
		}
	}
	return frames
}

// flush 把完整的 ES 数据交给轨道。丢包后只从真实 I 帧恢复，不能信任 RTP 头中的帧类型。
func (d *MP2VDecoder) flush(out []media.Frame) []media.Frame {
	if len(d.data) == 0 {
		return out
	}
	f := media.Frame{Codec: media.CodecMP2V, Data: d.data, PTS: d.pts, DTS: d.pts, HasMP2VStamp: true, MP2VStamp: d.stamp}
	d.data = nil
	if dts, ok := d.clock.Dts(f.PTS); ok {
		f.DTS = dts
	}
	if d.lost && !f.IsKey() {
		return out
	}
	d.lost = false
	return append(out, f)
}
