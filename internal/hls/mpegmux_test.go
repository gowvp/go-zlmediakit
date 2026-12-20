package hls

import (
	"slices"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// muxOut 是封装器交给出口的一批数据。
type muxOut struct {
	data      []byte
	timestamp uint64
	key       bool
}

// muxRecorder 收集封装器的全部输出。
type muxRecorder struct {
	mux  *mpegMuxer
	outs []muxOut
}

// newMuxRecorder 创建封装器，输出都记在 outs 里。
func newMuxRecorder() *muxRecorder {
	r := &muxRecorder{}
	r.mux = newMPEGMuxer(r.collect)
	return r
}

// collect 是封装器的出口：记下数据、时间戳和切点标记。封装器会复用输出缓冲，数据要复制一份，否则会被后面的输出盖掉。
func (r *muxRecorder) collect(data []byte, timestamp uint64, key bool) {
	r.outs = append(r.outs, muxOut{data: slices.Clone(data), timestamp: timestamp, key: key})
}

// feedGOP 输入一个关键帧访问单元（SPS、PPS、IDR 三个 NAL，同一时间戳）。
func (r *muxRecorder) feedGOP(dts uint64) {
	for _, nal := range [][]byte{nalSPS, nalPPS, nalIDR} {
		r.mux.inputFrame(h264Frame(nal, dts))
	}
}

// TestMPEGMuxer_AddTrack 不支持的编码被拒绝；同一种编码重复加入不重复记顺序；流数超过 4 条被拒绝。
func TestMPEGMuxer_AddTrack(t *testing.T) {
	r := newMuxRecorder()
	if r.mux.addTrack(fakeTrack{codec: media.CodecL16}) {
		t.Fatal("TS 不支持 L16")
	}
	if !r.mux.addTrack(fakeTrack{codec: media.CodecH264}) || !r.mux.haveVideo {
		t.Fatal("H.264 应被接受并标记有视频")
	}
	if !r.mux.addTrack(fakeTrack{codec: media.CodecH264}) || len(r.mux.order) != 1 {
		t.Fatalf("重复加入同一编码：order=%v", r.mux.order)
	}
	for range 2 {
		if !r.mux.addTrack(fakeTrack{codec: media.CodecAAC}) {
			t.Fatal("流数没超过 4 条应被接受")
		}
	}
	if r.mux.addTrack(fakeTrack{codec: media.CodecAAC}) {
		t.Fatal("第 5 条流应被拒绝")
	}
}

// TestMPEGMuxer_VideoCutPoints 只有视频时：一个访问单元在下一个时间戳的帧到来时输出，切片时间戳是它的解码时间戳，
// 只有含关键帧的访问单元是切点；最后一个访问单元靠 flush 输出。
func TestMPEGMuxer_VideoCutPoints(t *testing.T) {
	r := newMuxRecorder()
	r.mux.addTrack(fakeTrack{codec: media.CodecH264})
	r.feedGOP(0)
	r.mux.inputFrame(h264Frame(nalP, 40))
	r.mux.inputFrame(h264Frame(nalP, 80))
	if len(r.outs) != 2 {
		t.Fatalf("flush 之前应输出 2 批：%d", len(r.outs))
	}
	r.mux.flush()
	wantKeys, wantStamps := []bool{true, false, false}, []uint64{0, 40, 80}
	if len(r.outs) != 3 {
		t.Fatalf("应输出 3 批：%d", len(r.outs))
	}
	for i, o := range r.outs {
		if o.key != wantKeys[i] || o.timestamp != wantStamps[i] || len(o.data)%tsPacketSize != 0 || o.data[0] != tsSyncByte {
			t.Errorf("第 %d 批：key=%v timestamp=%d len=%d", i, o.key, o.timestamp, len(o.data))
		}
	}
	if u := parseTS(t, r.outs[1].data); len(u) != 1 || u[0].dts != 40*tsClock90k {
		t.Fatalf("第二批的 TS 时间戳应是 40 毫秒：%+v", u)
	}
}

// TestMPEGMuxer_AudioOnly 没有视频时每一帧音频都是切点，时间戳是音频自己的；没有 ADTS 头的 AAC 帧不处理。
func TestMPEGMuxer_AudioOnly(t *testing.T) {
	r := newMuxRecorder()
	r.mux.addTrack(fakeTrack{codec: media.CodecAAC})
	if !r.mux.inputFrame(aacFrame(100, 7)) || !r.mux.inputFrame(aacFrame(123, 7)) {
		t.Fatal("带 ADTS 头的 AAC 帧应被处理")
	}
	if r.mux.inputFrame(aacFrame(150, 0)) {
		t.Fatal("没有 ADTS 头的 AAC 帧不该处理")
	}
	if len(r.outs) != 2 || !r.outs[0].key || r.outs[0].timestamp != 100 || !r.outs[1].key || r.outs[1].timestamp != 123 {
		t.Fatalf("输出 %+v", r.outs)
	}
}

// TestMPEGMuxer_AudioFollowsVideo 有视频时音频帧不是切点，切片时间戳沿用视频的。
func TestMPEGMuxer_AudioFollowsVideo(t *testing.T) {
	r := newMuxRecorder()
	r.mux.addTrack(fakeTrack{codec: media.CodecH264})
	r.mux.addTrack(fakeTrack{codec: media.CodecAAC})
	r.feedGOP(0)
	r.mux.inputFrame(h264Frame(nalP, 40))
	r.mux.inputFrame(aacFrame(50, 7))
	if len(r.outs) != 2 || r.outs[1].key || r.outs[1].timestamp != 0 {
		t.Fatalf("音频帧：%+v", r.outs)
	}
	r.mux.flush()
	if len(r.outs) != 3 || r.outs[2].timestamp != 40 {
		t.Fatalf("flush 输出：%+v", r.outs)
	}
}

// TestMPEGMuxer_UnknownCodec 没有加过对应轨道的帧不处理。
func TestMPEGMuxer_UnknownCodec(t *testing.T) {
	r := newMuxRecorder()
	r.mux.addTrack(fakeTrack{codec: media.CodecH264})
	if r.mux.inputFrame(aacFrame(0, 7)) {
		t.Fatal("没有 AAC 轨道，帧不该被处理")
	}
}

// TestMPEGMuxer_ResetTracks 轨道重置：通知出口（数据为空）、丢掉合并器里没输出的帧、清空轨道；之后可以重新加轨道。
func TestMPEGMuxer_ResetTracks(t *testing.T) {
	r := newMuxRecorder()
	r.mux.addTrack(fakeTrack{codec: media.CodecH264})
	r.feedGOP(0)
	r.mux.resetTracks()
	if n := len(r.outs); n != 1 || r.outs[n-1].data != nil {
		t.Fatalf("重置应通知出口一次，数据为空：%+v", r.outs)
	}
	if r.mux.haveVideo || len(r.mux.tracks) != 0 || len(r.mux.order) != 0 {
		t.Fatal("重置后不该保留轨道")
	}
	if r.mux.inputFrame(h264Frame(nalP, 40)) {
		t.Fatal("重置后没有轨道，帧不该被处理")
	}
	if !r.mux.addTrack(fakeTrack{codec: media.CodecH264}) {
		t.Fatal("重置后应能重新加轨道")
	}
	r.mux.flush()
	if len(r.outs) != 1 {
		t.Fatal("重置时丢掉的帧不该再被输出")
	}
}

// TestMPEGMuxer_OtherVideoCodec 不需要拼访问单元的视频编码（比如 VP8）：每一帧直接输出，切片时间戳取它的解码时间戳；
// 这种编码认不出关键帧，所以不是切点；显示时间戳为 0 时用解码时间戳。
func TestMPEGMuxer_OtherVideoCodec(t *testing.T) {
	r := newMuxRecorder()
	if !r.mux.addTrack(fakeTrack{codec: media.CodecVP8}) {
		t.Fatal("TS 支持 VP8")
	}
	if !r.mux.inputFrame(media.Frame{Codec: media.CodecVP8, DTS: 40, Data: []byte{1, 2, 3}}) {
		t.Fatal("VP8 帧应被处理")
	}
	if len(r.outs) != 1 || r.outs[0].timestamp != 40 || r.outs[0].key {
		t.Fatalf("输出 %+v", r.outs)
	}
	if u := parseTS(t, r.outs[0].data); len(u) != 1 || u[0].pts != 40*tsClock90k || u[0].dts != 40*tsClock90k {
		t.Fatalf("TS 时间戳 %+v", u)
	}
}

// TestTSIndexed 同一编码的音频应进入不同 PID，未知编号和错误编码都不能写入已有轨道。
func TestTSIndexed(t *testing.T) {
	r := newMuxRecorder()
	for _, id := range []int{192, 193} {
		tr, err := media.NewAACTrack([]byte{0x12, 0x10}, nil)
		if err != nil {
			t.Fatal(err)
		}
		tr.SetIndex(id)
		if !r.mux.addTrack(tr) {
			t.Fatal("添加音频轨失败")
		}
	}
	var pids []int
	for _, id := range []int{192, 193} {
		f := media.Frame{Index: id, Codec: media.CodecAAC, Prefix: 7, Data: []byte{0xff, 0xf1, 0x50, 0x80, 0x01, 0x1f, 0xfc, byte(id)}}
		if !r.mux.inputFrame(f) {
			t.Fatal("输入 AAC 失败")
		}
		data := r.outs[len(r.outs)-1].data
		pkt := data[len(data)-tsPacketSize:]
		pids = append(pids, int(pkt[1]&0x1f)<<8|int(pkt[2]))
	}
	if pids[0] == pids[1] {
		t.Fatalf("两条轨道共用了 PID %v", pids)
	}
	if r.mux.inputFrame(media.Frame{Index: 194, Codec: media.CodecAAC, Prefix: 7}) || r.mux.inputFrame(media.Frame{Index: 192, Codec: media.CodecG711A}) {
		t.Fatal("错误的轨道或编码不应进入 TS")
	}
}
