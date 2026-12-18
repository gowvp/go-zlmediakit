package rtmpmedia

import (
	"testing"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// TestStreamDirectProxyH264AAC 直通模式下写入 H264+AAC 脚本后播放端能收到关键帧与配置。
// 允许超长：用例含推流、订阅与断言完整链路，拆分会丢失端到端语义。
func TestStreamDirectProxyH264AAC(t *testing.T) {
	t.Parallel()
	reg := NewRegistry(Config{DirectProxy: true, ContinuePushMS: 1000})
	pub, err := reg.Publish(t.Context(), rtmp.MediaInfo{Vhost: "__defaultVhost__", App: "live", Stream: "t1"}, rtmp.Peer{})
	if err != nil {
		t.Fatal(err)
	}
	if err := pub.SetMetaData(wireMeta()); err != nil {
		t.Fatal(err)
	}
	packets := []struct {
		typ     uint8
		payload []byte
	}{
		{w.TypeVideo, w.H264Config()},
		{w.TypeAudio, w.AACConfig()},
		{w.TypeVideo, w.H264Key()},
		{w.TypeAudio, w.AACFrame()},
		{w.TypeVideo, w.H264Inter()},
	}
	for _, p := range packets {
		if err := pub.WritePacket(&rtmp.Packet{Type: p.typ, Payload: p.payload}); err != nil {
			t.Fatal(err)
		}
	}
	src, err := reg.FindSource(t.Context(), rtmp.MediaInfo{Vhost: "__defaultVhost__", App: "live", Stream: "t1"}, rtmp.Peer{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := src.MetaData(); !ok {
		t.Fatal("应有元数据")
	}
	sub := src.Subscribe()
	var gotVideo int
	for item := range sub.C() {
		pkt := item.Data
		if pkt.Type == rtmp.TypeVideo && pkt.IsVideoKeyFrame() {
			gotVideo++
		}
		if gotVideo > 0 {
			break
		}
	}
	if gotVideo == 0 {
		t.Fatal("订阅应收到视频关键帧")
	}
	pub.Stop(0)
}

// wireMeta 把 rtmpwire 元数据对象转成 AMF map。
func wireMeta() rtmp.Object {
	return rtmp.Object{
		"duration":        0.0,
		"width":           64.0,
		"height":          48.0,
		"videocodecid":    7.0,
		"framerate":       25.0,
		"audiocodecid":    10.0,
		"audiosamplerate": 44100.0,
		"audiosamplesize": 16.0,
		"stereo":          false,
	}
}

// TestStream_haveVideoFollowsMetadata 「有视频」标志跟着元数据走，和官方 RtmpMediaSource::setMetaData 一致：
// 有 videocodecid 键且不是 null 就为真（数值 0、空串也算），没有就变回假；收到视频包也会置真。
func TestStream_haveVideoFollowsMetadata(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		meta rtmp.Object
		want bool
	}{
		{"声明视频", rtmp.Object{"videocodecid": 7.0, "audiocodecid": 10.0}, true},
		{"只有音频", rtmp.Object{"audiocodecid": 10.0}, false},
		{"数值 0 也算声明", rtmp.Object{"videocodecid": 0.0}, true},
		{"空串也算声明", rtmp.Object{"videocodecid": ""}, true},
		{"null 不算声明", rtmp.Object{"videocodecid": nil}, false},
	}
	cfg := Config{DirectProxy: true, ContinuePushMS: 1000}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStream(NewRegistry(cfg), "live/"+c.name, cfg)
			if err := s.SetMetaData(c.meta); err != nil {
				t.Fatal(err)
			}
			if s.haveVideo != c.want {
				t.Fatalf("haveVideo = %v，期望 %v", s.haveVideo, c.want)
			}
		})
	}
}

// TestStream_haveVideoReassigned 视频包先到、元数据后到且没有 videocodecid 时，标志被元数据覆盖成假（官方是赋值而不是只置真）。
func TestStream_haveVideoReassigned(t *testing.T) {
	t.Parallel()
	cfg := Config{DirectProxy: true, ContinuePushMS: 1000}
	s := newStream(NewRegistry(cfg), "live/reassigned", cfg)
	if err := s.WritePacket(&rtmp.Packet{Type: rtmp.TypeVideo, Payload: w.H264Config()}); err != nil {
		t.Fatal(err)
	}
	if !s.haveVideo {
		t.Fatal("收到视频包后应当置真")
	}
	if err := s.SetMetaData(rtmp.Object{"audiocodecid": 10.0}); err != nil {
		t.Fatal(err)
	}
	if s.haveVideo {
		t.Fatal("元数据没有 videocodecid，标志应当变回假")
	}
}

// TestStream_rebuildMetaDefaults 推流端元数据没有编码号、靠轨道重建 onMetaData 时：
// 直通模式只在推流端原有字段上补轨道字段，不加 duration、fileSize；重新封装模式的元数据完全由轨道生成，带标题元数据的这两个默认值、
// 不保留推流端的其它字段。
// 对照官方的黑盒用例见 conformance 的 TestRTMP_bridgeEdge（直通）、TestRTMP_bridgeEdgeRemux（重新封装）。
func TestStream_rebuildMetaDefaults(t *testing.T) {
	t.Parallel()
	for _, direct := range []bool{true, false} {
		cfg := Config{DirectProxy: direct, Enhanced: true, ContinuePushMS: 1000}
		s := newStream(NewRegistry(cfg), "live/rebuild_meta", cfg)
		if err := s.SetMetaData(rtmp.Object{"encoder": "unit"}); err != nil {
			t.Fatal(err)
		}
		for _, p := range []*rtmp.Packet{
			{Type: w.TypeVideo, Payload: w.H264Config()},
			{Type: w.TypeAudio, Payload: w.AACConfig()},
			{Type: w.TypeVideo, Payload: w.H264Key()},
			{Type: w.TypeAudio, Payload: w.AACFrame()},
		} {
			if err := s.WritePacket(p); err != nil {
				t.Fatal(err)
			}
		}
		meta, ok := s.MetaData()
		if !ok {
			t.Fatalf("directProxy=%v 应当有元数据", direct)
		}
		m, err := amfObject(meta)
		if err != nil {
			t.Fatal(err)
		}
		_, hasFileSize := m["fileSize"]
		if hasFileSize == direct {
			t.Fatalf("directProxy=%v 时 fileSize 存在与否不对: %v", direct, m)
		}
		if m["videocodecid"] == nil || m["audiocodecid"] == nil {
			t.Fatalf("应补上轨道字段: %v", m)
		}
		if kept := m["encoder"] == "unit"; kept != direct {
			t.Fatalf("directProxy=%v 时推流端字段 encoder 保留与否不对: %v", direct, m)
		}
	}
}
