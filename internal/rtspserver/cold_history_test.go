package rtspserver

import (
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// retainedColdPSOrigin 模拟真实TCP PS完整且持续保留历史的来源资格。
type retainedColdPSOrigin struct{}

// Type 返回PS收流来源类型。
func (retainedColdPSOrigin) Type() media.OriginType { return media.OriginRTPPush }

// URL 无网络地址的逻辑测试来源。
func (retainedColdPSOrigin) URL() string { return "" }

// Sock 无额外网络连接。
func (retainedColdPSOrigin) Sock() *media.SockInfo { return nil }

// Close 关闭逻辑测试来源。
func (retainedColdPSOrigin) Close() bool { return true }

// CanReplayPSRTSPHistory 模拟独立的持续收流及完整性确认。
func (retainedColdPSOrigin) CanReplayPSRTSPHistory() bool { return true }

// TestColdRTSPFirstIDRBatch 真实帧环、真实H264 RTP打包器验证首两切片及marker先于中间的音频，且后续帧继续正常输出。
// 允许超长：连续构造真实Muxer订阅、首IDR多切片编码和后续正常合并，必须保持同一媒体生命周期。
func TestColdRTSPFirstIDRBatch(t *testing.T) {
	opt := media.ProtocolOption{EnableAudio: true, EnableRTSP: true, RTSPDemand: true, MaxTrack: 2}
	m := media.NewMuxer(media.MediaTuple{}, opt, nil, media.MuxerConfig{GopCache: 1, Sink: media.SinkConfig{WaitTrackReady: time.Hour, WaitAddTrack: time.Hour, WaitAudioData: time.Hour, EnableAudio: true, UnreadyFrameCache: 64}}, media.MuxerEvents{})
	defer m.Close()
	m.SetOrigin(retainedColdPSOrigin{})
	v := media.NewH264Track([]byte{0x67, 0x42, 0x00, 0x1e}, []byte{0x68, 0xce, 0x06, 0xe2}, nil)
	a, err := media.NewAACTrack([]byte{0x12, 0x10}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !m.Sink().AddTrack(v) || !m.Sink().AddTrack(a) {
		t.Fatal("轨道未添加")
	}
	feed := func(f media.Frame) {
		t.Helper()
		if _, err := m.Sink().InputFrame(f); err != nil {
			t.Fatal(err)
		}
	}
	video := func(dts uint64, nal, first byte) media.Frame {
		return media.NewLengthPrefixedNAL(media.CodecH264, dts, dts, []byte{0, 0, 0, 2, nal, first})
	}
	audio := func(dts uint64) media.Frame {
		return media.Frame{Codec: media.CodecAAC, DTS: dts, PTS: dts, Data: []byte{1, 2, 3}}
	}
	// 初始化两条轨道后开始新的完整GOP，避免就绪前缓存影响被测首批。
	feed(video(0, 0x65, 0x80))
	feed(audio(0))
	feed(video(40, 0x41, 0x80))
	feed(video(100, 0x65, 0x80))
	feed(audio(110))
	feed(video(100, 0x65, 0x40))
	feed(video(140, 0x41, 0x80))
	feed(audio(150))
	sub := m.SubscribeLive(media.SchemaRTSP)
	defer sub.Close()
	if !sub.ColdReplayed() {
		t.Fatal("没有业务完整历史")
	}
	maker, err := rtp.NewMaker(rtp.MakerConfig{MTU: 1200, SampleRate: 90000})
	if err != nil {
		t.Fatal(err)
	}
	enc := rtp.NewH264Encoder(maker, rtp.VideoOptions{StapA: false})
	var packets []*rtp.Packet
	var firstBatch int
	flushed := false
	emit := func(f media.Frame) error {
		if f.Codec.TrackType() == media.TrackAudio {
			if !flushed {
				t.Fatal("音频提前进入首IDR")
			}
			return nil
		}
		packets = append(packets, enc.Input(f)...)
		return nil
	}
	flush := func() error {
		if flushed {
			t.Fatal("重复首批flush")
		}
		packets = append(packets, enc.Flush()...)
		firstBatch = len(packets)
		flushed = true
		return nil
	}
	if err := sendColdHistory(t.Context(), sub, emit, flush); err != nil {
		t.Fatal(err)
	}
	var idr int
	for i, p := range packets[:firstBatch] {
		if p.Payload()[0]&31 == 5 {
			idr++
		}
		if p.Mark() != (i == firstBatch-1) {
			t.Fatal("首IDR marker提前或缺失")
		}
		if p.Stamp() != 9000 {
			t.Fatal("首IDR时间戳改变")
		}
	}
	if idr != 2 || !packets[0].KeyStart || !flushed {
		t.Fatal("首批不含完整两切片IDR及配置")
	}
	// 下一P帧仍等待后续图像后正常发包，不通过首批门强制立即刷出。
	if len(packets) != firstBatch {
		t.Fatal("后续合并行为变化")
	}
}
