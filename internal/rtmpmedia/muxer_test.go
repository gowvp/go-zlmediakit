package rtmpmedia

import (
	"bytes"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// muxerRegistry 使用和进程一致的默认配置，让 Hook 的单流选项决定要不要创建 RTSP 源。
func muxerRegistry(hc *hook.Client) (*Registry, *media.Registry) {
	cfg := config.New()
	if hc == nil {
		hc = hook.New(cfg, nil)
	}
	mr := media.NewRegistry(nil)
	return NewServiceRegistry(func() Config { return ConfigFrom(cfg.Snapshot()) }, Services{Hooks: hc, Media: mr}), mr
}

// TestMuxerFrames 通过注册表订阅转协议帧，验证音视频内容、两种读者并存和关流后注销。
func TestMuxerFrames(t *testing.T) {
	reg, mr := muxerRegistry(nil)
	pub := publishN(t, reg, "frames", 1)[0]
	defer pub.Stop(0)
	if err := pub.WritePacket(&rtmp.Packet{Type: rtmp.TypeVideo}); err == nil || len(mr.List("", "", "", "")) != 0 {
		t.Fatal("空视频包不应建立媒体源")
	}
	feed(t, pub)
	src := mr.Find(media.SchemaRTSP, testVhost, "live", "frames")
	if src == nil || src.OriginType() != media.OriginRTMPPush {
		t.Fatal("RTSP 源没有挂到 RTMP 推流")
	}
	mux, err := media.MuxerFromSource(src)
	if err != nil {
		t.Fatal(err)
	}
	sub := mux.Subscribe(ring.SubOptions{})
	defer sub.Close()
	reader := pub.(*Publisher).stream.Subscribe()
	defer reader.Close()
	if src.TotalReaderCount() != 2 || src.Close(false) {
		t.Fatalf("两路观众在看时不应关流，人数 %d", src.TotalReaderCount())
	}
	checkMuxerFrames(t, pub, sub)
	pub.Stop(0)
	if len(mr.List("", "", "", "")) != 0 || sub.Err() == nil {
		t.Fatal("停推后应注销所有源并结束帧订阅")
	}
}

// checkMuxerFrames 既检查最近一组关键帧，也检查订阅后追加的 AAC 数据，避免只有轨道声明没有媒体。
func checkMuxerFrames(t *testing.T, pub rtmp.Publisher, sub *ring.Subscriber[media.FrameRef]) {
	t.Helper()
	pkt := testPackets()[3]
	pkt.Timestamp = 1234
	pkt.Payload[len(pkt.Payload)-1] ^= 1 // 订阅后写入独有的载荷，防止重放缓存被误当成实时帧。
	if err := pub.WritePacket(pkt); err != nil {
		t.Fatal(err)
	}
	deadline := time.NewTimer(testWait)
	defer deadline.Stop()
	var video, audio bool
	for !video || !audio {
		select {
		case item, ok := <-sub.C():
			if !ok {
				t.Fatalf("订阅提前结束：%v", sub.Err())
			}
			f := item.Data.Value()
			if len(f.Payload()) == 0 {
				t.Fatal("收到空帧")
			}
			video = video || f.Codec == media.CodecH264 && f.IsKey()
			audio = audio || f.Codec == media.CodecAAC && bytes.Equal(f.Payload(), pkt.Payload[2:])
		case <-deadline.C:
			t.Fatalf("帧订阅超时，关键帧 %t，AAC %t", video, audio)
		}
	}
}

// TestMuxerPublishOptions 验证鉴权返回的单流开关只影响转协议，保留原始 RTMP 入口。
func TestMuxerPublishOptions(t *testing.T) {
	sink := newHookSink(t, func(string) (int, string) { return 200, `{"code":0,"enable_rtsp":false}` })
	reg, mr := muxerRegistry(hookClient(t, sink, nil))
	pub := publishN(t, reg, "plain", 1)[0]
	defer pub.Stop(0)
	feed(t, pub)
	if mr.Find(media.SchemaRTSP, testVhost, "live", "plain") != nil || mr.Find(media.SchemaRTMP, testVhost, "live", "plain") == nil {
		t.Fatal("禁用 RTSP 时应保留 RTMP 直通")
	}
}

// TestMuxerDirectOnly 检查关闭全部转协议后仍会识别首组媒体，再恢复纯直通。
func TestMuxerDirectOnly(t *testing.T) {
	sink := newHookSink(t, func(string) (int, string) {
		return 200, `{"code":0,"enable_rtsp":false,"enable_hls":false,"enable_hls_fmp4":false,"enable_fmp4":false,"enable_mp4":false,"enable_ts":false}`
	})
	reg, mr := muxerRegistry(hookClient(t, sink, nil))
	pub := publishN(t, reg, "direct", 1)[0]
	defer pub.Stop(0)
	feed(t, pub)
	s := pub.(*Publisher).stream
	if rows := mr.List("", "", "", "direct"); len(rows) != 1 || rows[0].Schema() != media.SchemaRTMP {
		t.Fatal("纯直通应只登记 RTMP 源")
	}
	if !s.Muxer().Sink().AllTrackReady() {
		t.Fatal("纯直通没有等到首组媒体就绪")
	}
}

// TestRTMPWebRTC 让两路播放订阅同一个 RTMP 推流，验证独立读者都能收到关键帧和实时数据，停推后同时退出。
func TestRTMPWebRTC(t *testing.T) {
	reg, mr := muxerRegistry(nil)
	pub := publishN(t, reg, "rtc", 1)[0]
	defer pub.Stop(0)
	feed(t, pub)
	src := mr.Find(media.SchemaRTSP, testVhost, "live", "rtc")
	if src == nil {
		t.Fatal("RTMP 推流缺少同名 RTSP 源")
	}
	first, second := src.SubscribeRTP(), src.SubscribeRTP()
	if first == nil || second == nil {
		t.Fatal("WebRTC 无法订阅 RTMP 推流的帧")
	}
	defer first.Close()
	defer second.Close()
	if first == second || src.TotalReaderCount() != 2 {
		t.Fatalf("两路 WebRTC 需要独立订阅，读者数 %d", src.TotalReaderCount())
	}
	checkMuxerFrames(t, pub, first)
	checkMuxerFrames(t, pub, second)
	pub.Stop(0)
	if first.Err() == nil || second.Err() == nil || len(mr.List("", "", "", "rtc")) != 0 {
		t.Fatal("停推后应结束两路订阅并注销媒体源")
	}
}

// TestDirectProxyDoesNotRemux 验证直通不缓存无用的 RTMP 重封装帧，同时保留跨协议关键帧与实时音频。
func TestDirectProxyDoesNotRemux(t *testing.T) {
	reg, mr := muxerRegistry(nil)
	pub := publishN(t, reg, "direct-no-remux", 1)[0]
	defer pub.Stop(0)
	feed(t, pub)
	s := pub.(*Publisher).stream
	enc, ok := s.mux.vEnc.(*h264Encoder)
	if !ok || !s.cfg.DirectProxy {
		t.Fatal("expected a direct H264 publisher")
	}
	if len(enc.merger.cache) != 0 {
		t.Fatal("direct proxy retained frames for discarded RTMP encoding")
	}
	src := mr.Find(media.SchemaRTSP, testVhost, "live", "direct-no-remux")
	if src == nil {
		t.Fatal("missing converted RTSP source")
	}
	mux, err := media.MuxerFromSource(src)
	if err != nil {
		t.Fatal(err)
	}
	sub := mux.Subscribe(ring.SubOptions{})
	defer sub.Close()
	checkMuxerFrames(t, pub, sub)
}
