package rtmpmedia

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// TestRTCOutput 验证已鉴权的媒体帧只创建一个可订阅的源，并让断开清理晚于订阅建立。
func TestRTCOutput(t *testing.T) {
	reg, mr := newMediaRegistry(testConfig())
	info := testInfo("whip")
	opt := media.ProtocolOption{EnableRTMP: true, EnableAudio: true, MaxTrack: 1}
	out := reg.RTCOutput(info.MediaTuple, opt)
	defer out.Close()
	out.(media.MuxerAttacher).AttachMuxer(media.NewMuxer(info.MediaTuple, opt, nil, media.MuxerConfig{}, media.MuxerEvents{}))
	out.AddTrack(media.NewOpusTrack(nil))
	out.AddTrackCompleted()
	if reg.lookup(streamKey(info)) != nil {
		t.Fatal("没有媒体帧就登记了 RTMP")
	}
	if !out.InputFrame(media.Frame{Codec: media.CodecOpus, Data: []byte{0xf8, 0xff, 0xfe}}) {
		t.Fatal("没有接收 Opus 帧")
	}
	src := mr.Find(media.SchemaRTMP, info.Vhost, info.App, info.Stream)
	s := reg.lookup(streamKey(info))
	if src == nil || s == nil || src.Attachment() != s {
		t.Fatal("全局媒体源和 RTMP 播放端没有共享同一个包环")
	}
	if _, err := reg.Publish(t.Context(), info, testPeer(nil)); !errors.Is(err, rtmp.ErrAlreadyPublishing) {
		t.Fatalf("同名 RTMP 抢占已发布流 %v", err)
	}
	sub := s.Subscribe()
	defer sub.Close()
	if out.ReaderCount() != 1 {
		t.Fatal("RTMP 订阅未计数")
	}
	out.Close()
	if sub.Err() == nil || reg.lookup(streamKey(info)) != nil || len(mr.List("", "", "", "")) != 0 {
		t.Fatal("停推没有同时关闭包环并清理两处登记")
	}
}

// TestRTCOutputDemand 从配置开启按需封包，验证观众离开后暂停，重置轨道时不留旧源。
func TestRTCOutputDemand(t *testing.T) {
	info := testInfo("demand")
	cfg := config.New()
	if _, err := cfg.Update(map[string]string{"protocol.rtmp_demand": "1"}, nil, filepath.Join(t.TempDir(), "config.ini")); err != nil {
		t.Fatal(err)
	}
	opt := media.NewProtocolOption(cfg.Snapshot())
	opt.MaxTrack = 1
	if NewRegistry(testConfig()).RTCOutput(info.MediaTuple, opt) != nil {
		t.Fatal("未接媒体源表时不应创建输出")
	}
	reg, mr := newMediaRegistry(testConfig())
	out := reg.RTCOutput(info.MediaTuple, opt)
	defer out.Close()
	parent := media.NewMuxer(info.MediaTuple, opt, nil, media.MuxerConfig{}, media.MuxerEvents{})
	defer parent.Close()
	out.(media.MuxerAttacher).AttachMuxer(parent)
	out.AddTrack(media.NewOpusTrack(nil))
	out.AddTrackCompleted()
	frame := media.Frame{Codec: media.CodecOpus, Data: []byte{0xf8, 0xff, 0xfe}}
	if !out.InputFrame(frame) || out.InputFrame(frame) || out.IsEnabled() {
		t.Fatal("按需输出应先登记，无观众时暂停")
	}
	s := reg.lookup(streamKey(info))
	sub := s.Subscribe()
	if !out.IsEnabled() || !out.InputFrame(frame) {
		t.Fatal("观众订阅后没有恢复封包")
	}
	sub.Close()
	if out.InputFrame(frame) || out.IsEnabled() || len(s.proxyRing.Cached()) > 0 {
		t.Fatal("观众离开后没有清空包环并暂停")
	}
	out.ResetTracks()
	if reg.lookup(streamKey(info)) != nil || len(mr.List("", "", "", "")) != 0 {
		t.Fatal("重置后还留有旧的 RTMP 媒体源")
	}
}
