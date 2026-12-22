package rtmpmedia

import (
	"testing"
	"time"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// countSink 记下轨道齐全的次数，以及齐全之前、之后各收到多少帧。
type countSink struct {
	done          int
	before, after int
}

// OnTrack 不关心轨道，空实现。
func (g *countSink) OnTrack(media.Track) {}

// OnFrame 按轨道是否已经齐全分别计数。
func (g *countSink) OnFrame(media.Frame) error {
	if g.done == 0 {
		g.before++
	} else {
		g.after++
	}
	return nil
}

// OnTracksDone 记一次轨道齐全。
func (g *countSink) OnTracksDone() { g.done++ }

// gateInputs 依次是 H264 配置、AAC 配置、H264 关键帧、AAC 裸帧，对应推流端省略元数据时的真实发送顺序。
func gateInputs() []*rtmp.Packet {
	return []*rtmp.Packet{
		{Type: rtmp.TypeVideo, Payload: w.H264Config()},
		{Type: rtmp.TypeAudio, Payload: w.AACConfig()},
		{Type: rtmp.TypeVideo, Payload: w.H264Key()},
		{Type: rtmp.TypeAudio, Timestamp: 40, Payload: w.AACFrame()},
	}
}

// TestDemuxer_noMetaWaitsForAudioFrame 推流端没发元数据时，只有配置包和视频关键帧还不算轨道齐全，
// 要等 AAC 收到第一帧才齐全（官方 MediaSink 要求每条轨道都收到过帧）。
func TestDemuxer_noMetaWaitsForAudioFrame(t *testing.T) {
	t.Parallel()
	sink := &countSink{}
	d := NewDemuxer(Config{Sink: media.SinkConfig{WaitAudioData: time.Hour}}, sink, nil)
	in := gateInputs()
	for i, pkt := range in[:3] {
		if err := d.InputRtmp(pkt); err != nil {
			t.Fatal(err)
		}
		if sink.done != 0 {
			t.Fatalf("第 %d 个包之后还没收到音频帧，轨道不应齐全", i+1)
		}
	}
	if !d.holdingFrames() {
		t.Fatal("音视频轨都建出、还没齐全时应当留住帧")
	}
	if err := d.InputRtmp(in[3]); err != nil {
		t.Fatal(err)
	}
	if sink.done != 1 {
		t.Fatalf("收到音频帧后轨道应当齐全一次，得到 %d", sink.done)
	}
	if d.holdingFrames() {
		t.Fatal("轨道齐全后不应再留帧")
	}
}

// TestDemuxer_noMetaAudioTimeout 音频轨建出后一直没有帧，超过 wait_audio_track_data_ms 就不再等它，视频帧到达时轨道齐全。
func TestDemuxer_noMetaAudioTimeout(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	sink := &countSink{}
	d := NewDemuxer(Config{Sink: media.SinkConfig{WaitAudioData: time.Second}}, sink, func() time.Time { return now })
	in := gateInputs()
	for _, pkt := range in[:3] {
		if err := d.InputRtmp(pkt); err != nil {
			t.Fatal(err)
		}
	}
	if sink.done != 0 {
		t.Fatal("音频还没超时，轨道不应齐全")
	}
	now = now.Add(2 * time.Second)
	if err := d.InputRtmp(&rtmp.Packet{Type: rtmp.TypeVideo, Timestamp: 40, Payload: w.H264Inter()}); err != nil {
		t.Fatal(err)
	}
	if sink.done != 1 {
		t.Fatalf("音频超时后视频帧应让轨道齐全，得到 %d", sink.done)
	}
}

// TestHeldFrames_drain 留下的帧按轨道首次出现的逆序补发，轨道内保持到达顺序，补发后清空。
func TestHeldFrames_drain(t *testing.T) {
	t.Parallel()
	var h heldFrames
	video := func(dts uint64) media.Frame { return media.Frame{Codec: media.CodecH264, DTS: dts} }
	audio := func(dts uint64) media.Frame { return media.Frame{Codec: media.CodecAAC, DTS: dts} }
	for _, f := range []media.Frame{video(1), video(2), audio(3), video(4), audio(5)} {
		h.add(f, 100)
	}
	var got []uint64
	for _, f := range h.drain() {
		got = append(got, f.DTS)
	}
	want := []uint64{3, 5, 1, 2, 4}
	if len(got) != len(want) {
		t.Fatalf("补发 %v，期望 %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("补发 %v，期望 %v", got, want)
		}
	}
	if len(h.drain()) != 0 {
		t.Fatal("补发后应当清空")
	}
}

// TestHeldFrames_limit 某条轨道留下的帧超过上限就整条清空重来，避免轨道迟迟不就绪时占满内存。
func TestHeldFrames_limit(t *testing.T) {
	t.Parallel()
	var h heldFrames
	for i := range 5 {
		h.add(media.Frame{Codec: media.CodecH264, DTS: uint64(i)}, 2)
	}
	got := h.drain()
	if len(got) != 2 || got[0].DTS != 3 || got[1].DTS != 4 {
		t.Fatalf("超过上限后应当只剩清空之后的帧，得到 %v", got)
	}
}

// TestMuxer_remakeConfigBeforeTracksDone 轨道还没齐全时收到配置包不输出序列头，齐全时统一输出一次，
// 否则同一份配置会被重复写入并重复统计。
func TestMuxer_remakeConfigBeforeTracksDone(t *testing.T) {
	t.Parallel()
	var out []*rtmp.Packet
	m := NewMuxer(Config{}, func(p *rtmp.Packet) {
		if p.IsConfigFrame() {
			out = append(out, p)
		}
	})
	d := NewDemuxer(Config{Sink: media.SinkConfig{WaitAudioData: time.Hour}}, m, nil)
	for _, pkt := range gateInputs()[:2] {
		if err := d.InputRtmp(pkt); err != nil {
			t.Fatal(err)
		}
		m.RemakeConfig(pkt.Type)
	}
	if len(out) != 0 {
		t.Fatalf("轨道未齐全时不应输出序列头，得到 %d 个", len(out))
	}
	m.OnTracksDone()
	if len(out) != 2 {
		t.Fatalf("轨道齐全时应输出视频和音频序列头各一个，得到 %d 个", len(out))
	}
}
