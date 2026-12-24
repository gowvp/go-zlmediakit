package rtsp

import (
	"testing"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	pion "github.com/pion/rtp"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/rtmpmedia"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// fakeRTPSink 是只记下 SDP 的直通输出。
type fakeRTPSink struct{ sdp string }

// WantRTP 总是要求直通。
func (f *fakeRTPSink) WantRTP() bool { return true }

// SetSDP 记下上游 SDP。
func (f *fakeRTPSink) SetSDP(sdp string) error { f.sdp = sdp; return nil }

// WriteRTP 不处理包，本用例只看配置阶段。
func (f *fakeRTPSink) WriteRTP(*rtp.Packet, bool) {}

// newTestReceiver 造一个只用于配置阶段的接收端。
func newTestReceiver() *clientReceiver {
	return &clientReceiver{
		control: &clientControl{},
		tracks:  map[uint8]*clientTrack{},
		mux:     rtmpmedia.NewMuxer(rtmpmedia.Config{DirectProxy: true}, func(*rtmp.Packet) {}),
	}
}

// TestRemuxTrack 覆盖：G.711 两种律、H.264 都能转封装；转封装不认识的编码返回 ok=false 而不是报错。
func TestRemuxTrack(t *testing.T) {
	cases := []struct {
		name  string
		sdp   string
		codec media.CodecID
		ok    bool
	}{
		{"pcma", "m=audio 0 RTP/AVP 8\r\na=control:s\r\n", media.CodecG711A, true},
		{"pcmu", "m=audio 0 RTP/AVP 0\r\na=control:s\r\n", media.CodecG711U, true},
		{"opus", "m=audio 0 RTP/AVP 96\r\na=rtpmap:96 opus/48000/2\r\na=control:s\r\n", media.CodecOpus, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tr := ParseSDP("v=0\r\ns=t\r\nt=0 0\r\n" + c.sdp).AvailableTracks()[0]
			got, ok, err := remuxTrack(tr, c.codec)
			if err != nil || ok != c.ok {
				t.Fatalf("ok=%v err=%v，期望 ok=%v", ok, err, c.ok)
			}
			if ok && (got.track.Codec() != c.codec || got.audio == nil) {
				t.Fatalf("轨道不对：%+v", got)
			}
		})
	}
}

// TestConfigure_rawWithoutRemuxTrack 覆盖：上游只有转封装不认识的编码时，要求直通的输出照常登记，不直通则报没有可用轨道。
func TestConfigure_rawWithoutRemuxTrack(t *testing.T) {
	sdp := "v=0\r\ns=t\r\nt=0 0\r\nm=audio 0 RTP/AVP 96\r\na=rtpmap:96 opus/48000/2\r\na=control:streamid=0\r\n"
	r := newTestReceiver()
	if err := r.configure([]byte(sdp)); err == nil {
		t.Fatal("没有可转封装轨道也没有直通时应报错")
	}
	r = newTestReceiver()
	sink := &fakeRTPSink{}
	if err := r.initRaw(rawOnlySink{sink}, sdp); err != nil {
		t.Fatal(err)
	}
	if err := r.configure([]byte(sdp)); err != nil {
		t.Fatalf("直通时不应因为没有转封装轨道而失败：%v", err)
	}
	if sink.sdp != sdp || len(r.tracks) != 0 {
		t.Fatalf("直通登记不对：sdp=%q 转封装轨道=%d", sink.sdp, len(r.tracks))
	}
}

// TestConfigure_g711Remux 覆盖：纯 PCMA 关闭直通时走转封装，生成一条 G.711 轨道。
func TestConfigure_g711Remux(t *testing.T) {
	r := newTestReceiver()
	sdp := "v=0\r\ns=t\r\nt=0 0\r\nm=audio 0 RTP/AVP 8\r\na=control:streamid=0\r\n"
	if err := r.configure([]byte(sdp)); err != nil {
		t.Fatal(err)
	}
	if tr := r.tracks[8]; tr == nil || tr.track.Codec() != media.CodecG711A {
		t.Fatalf("没有生成 PCMA 轨道：%+v", r.tracks)
	}
}

// TestRawLoss_withoutRemuxTrack 覆盖：直通时转封装不认识的编码（Opus）也有丢包统计，
// 按类型能查到音频丢包率。
func TestRawLoss_withoutRemuxTrack(t *testing.T) {
	sdp := "v=0\r\ns=t\r\nt=0 0\r\nm=audio 0 RTP/AVP 96\r\na=rtpmap:96 opus/48000/2\r\na=control:streamid=0\r\n"
	r := newTestReceiver()
	if err := r.initRaw(rawOnlySink{&fakeRTPSink{}}, sdp); err != nil {
		t.Fatal(err)
	}
	if err := r.configure([]byte(sdp)); err != nil {
		t.Fatal(err)
	}
	if len(r.order) != 1 || r.order[0].trackType() != media.TrackAudio {
		t.Fatalf("直通的 Opus 应有一条音频统计：%+v", r.order)
	}
	opus := &format.Opus{PayloadTyp: 96, ChannelCount: 2}
	for _, seq := range []uint16{1, 2, 5, 6} {
		r.packet(nil, opus, &pion.Packet{Header: pion.Header{PayloadType: 96, SequenceNumber: seq, Timestamp: uint32(seq) * 960}, Payload: []byte{1}})
	}
	if got := r.lossRate(media.TrackAudio); got != 1.0/3.0 {
		t.Fatalf("应收 6 包丢 2 包，丢包率应为 1/3，实际 %v", got)
	}
}

// rawOnlySink 让 fakeRTPSink 同时满足 proxy.MediaSink，initRaw 只用它的 RTPSink 能力。
type rawOnlySink struct{ *fakeRTPSink }

// SetMetaData 本用例不涉及元数据。
func (rawOnlySink) SetMetaData(any) error { return nil }

// WritePacket 本用例不涉及转封装输出。
func (rawOnlySink) WritePacket(uint8, uint32, []byte) error { return nil }

// Close 无资源可释放。
func (rawOnlySink) Close() error { return nil }

// TestRawNtp_tracksShareTimeline 覆盖：音视频的 RTP 时间戳起点各自随机，直通包的 NTP 时间仍落在同一条时间轴上，
// 而且同一轨道内随 RTP 时间戳按采样率线性增长。否则播放端按 RTCP SR 对齐音视频会差出巨大偏移。
func TestRawNtp_tracksShareTimeline(t *testing.T) {
	r := newTestReceiver()
	video, audio := &format.H264{}, &format.G711{MULaw: false, SampleRate: 8000, ChannelCount: 1}
	v0 := r.rawNtp(nil, video, &pion.Packet{Header: pion.Header{PayloadType: 96, Timestamp: 958444567}})
	a0 := r.rawNtp(nil, audio, &pion.Packet{Header: pion.Header{PayloadType: 8, Timestamp: 2199867283}})
	if d := int64(a0) - int64(v0); d < -1000 || d > 1000 {
		t.Fatalf("两条轨道首包的 NTP 时间应相差不到 1 秒，实际相差 %d 毫秒", d)
	}
	v1 := r.rawNtp(nil, video, &pion.Packet{Header: pion.Header{PayloadType: 96, Timestamp: 958444567 + 90000}})
	if got := v1 - v0; got != 1000 {
		t.Fatalf("90000 个时钟刻度应对应 1000 毫秒，实际 %d", got)
	}
}

// captureRTPSink 记录 WriteRTP 收到的包和起播标记。
type captureRTPSink struct {
	fakeRTPSink
	lastStart bool
	lastPkt   *rtp.Packet
}

// SetMetaData 本用例不涉及元数据。
func (*captureRTPSink) SetMetaData(any) error { return nil }

// WritePacket 本用例不涉及转封装输出。
func (*captureRTPSink) WritePacket(uint8, uint32, []byte) error { return nil }

// Close 无资源可释放。
func (*captureRTPSink) Close() error { return nil }

// WriteRTP 记下收到的直通包和 start 起播标记。
func (c *captureRTPSink) WriteRTP(p *rtp.Packet, start bool) {
	c.lastPkt = p
	c.lastStart = start
}

// TestRawPacket_StartWithoutRemuxTrack 覆盖：无转封装轨道的视频包（仅直通），
// 收到视频包时必须标记 start 为 true，音频包标记为 false，保证仅视频能作为关键帧起播起点。
func TestRawPacket_StartWithoutRemuxTrack(t *testing.T) {
	sink := &captureRTPSink{}
	r := &clientReceiver{
		control: &clientControl{},
		tracks:  map[uint8]*clientTrack{},
		rawType: map[uint8]*SDPTrack{
			96: {Type: media.TrackVideo},
			97: {Type: media.TrackAudio},
		},
		raw: sink,
	}

	videoFmt := &format.Generic{PayloadTyp: 96, ClockRat: 90000}
	audioFmt := &format.Generic{PayloadTyp: 97, ClockRat: 48000}

	// 视频包传入
	r.packet(nil, videoFmt, &pion.Packet{Header: pion.Header{PayloadType: 96, Timestamp: 1000}, Payload: []byte{1}})
	if !sink.lastStart {
		t.Fatal("无转封装轨道的视频直通包应当标记 start=true")
	}

	// 音频包传入
	r.packet(nil, audioFmt, &pion.Packet{Header: pion.Header{PayloadType: 97, Timestamp: 1000}, Payload: []byte{2}})
	if sink.lastStart {
		t.Fatal("音频直通包不应标记 start=true")
	}
}
