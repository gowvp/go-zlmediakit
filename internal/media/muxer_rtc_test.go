package media

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/ring"
)

// TestRTCAudioReplay 只有开启 WebRTC 的纯音频来源能按需回放两包，普通订阅仍遵守原来的缓存上限。
func TestRTCAudioReplay(t *testing.T) {
	for _, enable := range []bool{false, true} {
		opt := allOptions()
		opt.MaxTrack = 1
		r := newRig(t, opt, func(c *MuxerConfig) { c.RTCAudio = enable })
		r.addTracks(t, CodecG711A)
		feedAll(t, r.m.Sink(), []Frame{g711Frame(0), g711Frame(20), g711Frame(40)})
		if got := r.m.TotalReaders(); got != 0 {
			t.Fatal("缓存不应增加读者", got)
		}
		normal := r.m.Subscribe(ring.SubOptions{})
		rtc := r.m.SubscribeRTP()
		expected := 1
		if enable {
			expected = 2
		}
		if len(normal.C()) != 1 || len(rtc.C()) != expected || r.m.TotalReaders() != 2 {
			t.Fatalf("开启=%t 普通=%d RTC=%d 人数=%d", enable, len(normal.C()), len(rtc.C()), r.m.TotalReaders())
		}
		if enable && (<-rtc.C()).Data.Value().DTS != 20 {
			t.Fatal("缺少上一音频包")
		}
		feedAll(t, r.m.Sink(), []Frame{g711Frame(60)})
		for _, sub := range []*ring.Subscriber[FrameRef]{rtc, normal} {
			if len(sub.C()) != 2 || (<-sub.C()).Data.Value().DTS != 40 || (<-sub.C()).Data.Value().DTS != 60 {
				t.Fatal("回放与实时帧顺序错误")
			}
			sub.Close()
		}
		cold := r.m.Subscribe(ring.SubOptions{NoCache: true})
		if len(cold.C()) != 0 {
			t.Fatal("NoCache 收到了缓存")
		}
		cold.Close()
		if r.m.TotalReaders() != 0 {
			t.Fatal("读者没有回收")
		}
		r.m.Close()
	}
}

// TestRTCReplayWithoutRTSP 关闭 RTSP 注册后，播放器找不到来源，帧环也不需要额外保留音频包。
func TestRTCReplayWithoutRTSP(t *testing.T) {
	opt := allOptions()
	opt.MaxTrack = 1
	opt.EnableRTSP = false
	r := newRig(t, opt, func(c *MuxerConfig) { c.RTCAudio = true })
	defer r.m.Close()
	r.addTracks(t, CodecG711A)
	feedAll(t, r.m.Sink(), []Frame{g711Frame(0), g711Frame(20), g711Frame(40)})
	sub := r.m.SubscribeRTP()
	defer sub.Close()
	if len(sub.C()) != 1 || len(r.m.ensureRing().Cached()) != 1 {
		t.Fatal("关闭 RTSP 后不应扩大音频缓存")
	}
}

// TestRTCReplayVideo 启用 RTC 不扩大视频 GOP 缓存，也不改变超出缓存上限的普通订阅。
func TestRTCReplayVideo(t *testing.T) {
	opt := allOptions()
	opt.MaxTrack = 1
	opt.EnableAudio = false
	r := newRig(t, opt, func(c *MuxerConfig) { c.RTCAudio = true })
	defer r.m.Close()
	r.addTracks(t, CodecH264)
	r.publish(t, false)
	r.m.writeRing(Frame{Codec: CodecH264, Data: []byte{0x41, 0x80}})
	r.m.writeRing(Frame{Codec: CodecH264, Data: []byte{0x65, 0x80}, DTS: 40})
	sub := r.m.Subscribe(ring.SubOptions{MaxGop: 3})
	defer sub.Close()
	if len(r.m.ensureRing().Cached()) != 1 || len(sub.C()) != 1 || (<-sub.C()).Data.Value().DTS != 40 {
		t.Fatal("视频缓存应只保留最后一组关键帧")
	}
}
