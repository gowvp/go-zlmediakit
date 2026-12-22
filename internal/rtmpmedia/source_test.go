package rtmpmedia

import (
	"testing"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/media"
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

// TestDirectProxyTracks 检查纯直通也会处理实际配置，不能把元数据声明当成轨道已经就绪。
// av01 的序列头取自上游 av1_rtmp_metadata.py 的 AV1 packet prefixes，故意不给元数据宽高。
func TestDirectProxyTracks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		id     float64
		config []byte
	}{
		{"H264", 7, w.H264Config()},
		{"H265", 0x68766331, w.H265ConfigEnhanced()},
		{"AV1", 0x61763031, []byte("\x90av01\x81\x0c\x0c\x00\x0a\x0c\x00\x00\x00\x62\xea\x7f\xec\xfb\x95\xf2\x00\x80")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			s := newStream(NewRegistry(cfg), tc.name, cfg)
			if err := s.SetMetaData(rtmp.Object{"videocodecid": tc.id, "audiocodecid": 10.0, "framerate": 60.0}); err != nil {
				t.Fatal(err)
			}
			if len(s.Tracks(true)) != 0 {
				t.Fatal("只有声明时轨道不应就绪")
			}
			for _, p := range []*rtmp.Packet{{Type: w.TypeVideo, Payload: tc.config}, {Type: w.TypeAudio, Payload: []byte{0xaf, 0, 0x11, 0x90}}} {
				if err := s.WritePacket(p); err != nil {
					t.Fatal(err)
				}
			}
			tracks := s.Tracks(true)
			if len(tracks) != 2 {
				t.Fatalf("期望两条就绪轨道，得到 %d", len(tracks))
			}
			a, v := tracks[0].Info(), tracks[1].Info()
			if a.SampleRate != 48000 || a.Channels != 2 || v.CodecName != tc.name || v.Width == 0 || v.Height == 0 {
				t.Fatalf("实际配置未生效 %+v %+v", a, v)
			}
			if tc.name == "AV1" && (v.Width != 2560 || v.Height != 1440 || v.FPS != 60) {
				t.Fatalf("AV1 轨道不符 %+v", v)
			}
		})
	}
}

// TestDirectAV1Sequence 只有正确的序列头才可决定画面尺寸，带时间分隔符的帧也能补齐缺省配置。
func TestDirectAV1Sequence(t *testing.T) {
	cfg := testConfig()
	s := newStream(NewRegistry(cfg), "av1", cfg)
	write := func(payload string) {
		t.Helper()
		if err := s.WritePacket(&rtmp.Packet{Type: w.TypeVideo, Payload: []byte(payload)}); err != nil {
			t.Fatal(err)
		}
	}
	write("\x90av01\x81\x0c\x0c\x00\x0a\x0c\x00")
	write("\x91av01\x12\x00\x0a\xff")
	if len(s.Tracks(true)) != 0 {
		t.Fatal("截断数据不能使轨道就绪")
	}
	write("\x91av01\x12\x00\x0a\x0c\x00\x00\x00\x62\xea\x7f\xec\xfb\x95\xf2\x00\x80")
	write("\x90av01\x80\x0c\x0c\x00")
	tracks := s.Tracks(true)
	if len(tracks) != 1 || tracks[0].Info().Width != 2560 || tracks[0].Info().Height != 1440 {
		t.Fatal("AV1 帧中的序列头应能补齐宽高，异常配置也不应丢失已有参数")
	}
}

// TestDirectAV1RejectsCodecChange 已经建好 AV1 轨道后收到其他编码的包，应拒绝而不是当成 AV1 数据读取。
func TestDirectAV1RejectsCodecChange(t *testing.T) {
	cfg := testConfig()
	s := newStream(NewRegistry(cfg), "mixed", cfg)
	if err := s.SetMetaData(rtmp.Object{"videocodecid": "av01"}); err != nil {
		t.Fatal(err)
	}
	if err := s.WritePacket(&rtmp.Packet{Type: w.TypeVideo, Payload: w.H265ConfigEnhanced()}); err == nil {
		t.Fatal("AV1 轨道不应接受 H265 配置")
	}
}

// TestDirectAV1HeaderOnly 本机 ffmpeg 直接编码 AV1 可能发出只有增强头的包。
// 官方 VpxRtmpDecoder 即使已有元数据轨道也会检查每个增强包的长度，不能当成有效的配置或帧。
func TestDirectAV1HeaderOnly(t *testing.T) {
	s := newStream(NewRegistry(testConfig()), "short", testConfig())
	if err := s.SetMetaData(rtmp.Object{"videocodecid": "av01"}); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{"\x90av01", "\x91av01", "\x94av01"} {
		if err := s.WritePacket(&rtmp.Packet{Type: w.TypeVideo, Payload: []byte(data)}); err != errShortVideoPacket {
			t.Errorf("增强包 %x 只有头，应报长度错误，得到 %v", data, err)
		}
	}
}

// TestStreamPlayers 验证返回列表是独立快照，退订一条连接不会影响另一条 RTMPS 播放连接，也不会列在别的协议下。
func TestStreamPlayers(t *testing.T) {
	src := media.NewSource(media.SchemaRTMP, media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: "players"}, false, nil)
	other := media.NewSource(media.SchemaRTSP, src.Tuple(), false, nil)
	s := &Stream{mediaSrc: src}
	peer := testPeer(nil)
	stop := s.TrackPlayer(peer, rtmp.SessionKind)
	peer.ID = "8-24"
	stopTLS := s.TrackPlayer(peer, rtmp.SecureSessionKind)
	got := src.Players()
	if len(got) != 2 || got[0].Sock.Identifier != "7-23" || got[1].Sock.Identifier != peer.ID {
		t.Fatalf("播放器信息不完整 %v", got)
	}
	if n := len(other.Players()); n != 0 {
		t.Fatalf("RTMP 观看者不应出现在其他协议下 %d", n)
	}
	got[1].TypeID = ""
	stop()
	stop()
	if live := src.Players(); len(live) != 1 || live[0].TypeID != rtmp.SecureSessionKind {
		t.Fatalf("重复退订影响了其他连接 %v", live)
	}
	stopTLS()
	if live := src.Players(); len(live) != 0 {
		t.Fatalf("退订后还存在播放器 %v", live)
	}
	if (&Stream{}).TrackPlayer(peer, rtmp.SessionKind) != nil {
		t.Fatal("没有媒体源时不应登记观看者")
	}
}
