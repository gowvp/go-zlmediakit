package rtpserver

import (
	"fmt"
	"slices"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
)

// TestConfigRTPOutputs 用配置控制 RTMP、分片 HLS 和音频，检查真实登记的协议与 RTSP 轨道。
// 只发两组各三十帧的 PS 数据，未接磁盘工厂，所以不拿注册结果证明切片可播。
func TestConfigRTPOutputs(t *testing.T) {
	for _, tc := range []struct {
		rtmp, fragmented, audio string
		want                    []string
		tracks                  int
	}{
		{"0", "1", "0", []string{"fmp4", "hls", "hls.fmp4", "rtsp", "ts"}, 1},
		{"1", "0", "1", []string{"fmp4", "hls", "rtmp", "rtsp", "ts"}, 2},
	} {
		env := newTestEnv(t, nil, map[string]string{
			"protocol.enable_rtmp": tc.rtmp, "protocol.enable_hls_fmp4": tc.fragmented, "protocol.enable_audio": tc.audio,
		})
		p := newProcess(env, testTuple, TrackAll)
		defer p.Close()
		if err := feed(p, true, psPackets(t, 1, 30)); err != nil {
			t.Fatal(err)
		}
		eventually(t, "所有协议登记", func() bool { return len(schemasOf(env)) >= len(tc.want) })
		if got := schemasOf(env); !slices.Equal(got, tc.want) {
			t.Errorf("已登记 %v，期望 %v", got, tc.want)
		}
		src := env.Registry.Find("rtsp", media.DefaultVhost, "rtp", "live")
		if src == nil {
			t.Fatal("缺少 RTSP 源")
		}
		tracks := src.Tracks(true)
		if len(tracks) != tc.tracks || tracks[len(tracks)-1].Codec() != media.CodecH264 || tc.tracks == 2 && tracks[0].Codec() != media.CodecAAC {
			t.Fatalf("要求 %d 条轨道，末轨为 H264，实际 %v", tc.tracks, tracks)
		}
	}
}

// TestConfigPacketLimits 用短 NAL 核对聚合开销和首次出包，再用大帧核对分片数。
// 两组配置都走收流侧统计打包器，每帧最多产生四个包，只验证计数路径，不把它当作实际发包。
func TestConfigPacketLimits(t *testing.T) {
	for _, tc := range []struct {
		mtu, audioMTU, stap, immediate string
		small, audio, video            int
	}{
		{"300", "600", "0", "1", 18, 2, 4},
		{"600", "300", "1", "0", 21, 4, 2},
	} {
		env := newTestEnv(t, nil, map[string]string{
			"rtp.videoMtuSize": tc.mtu, "rtp.audioMtuSize": tc.audioMTU, "rtp.h264_stap_a": tc.stap, "rtp.lowLatency": tc.immediate,
		})
		o := env.rtspOutput(testTuple, media.ProtocolOption{}).(*rtspOutput)
		video := configTrack(t, o, media.CodecH264)
		audio := configTrack(t, o, media.CodecAAC)
		small := media.Frame{Codec: media.CodecH264, Data: []byte{0x61, 0x80}}
		large := media.Frame{Codec: media.CodecH264, Data: make([]byte, 1000), DTS: 40}
		large.Data[0] = 0x61
		first, second := video(small), video(large)
		if tc.immediate == "0" {
			if len(first) != 0 {
				t.Fatal("关闭低延迟时第一帧要等下个时间戳")
			}
			first, second = second, video(small)
		}
		if len(first) != 1 || first[0].WireSize() != tc.small || len(second) != tc.video {
			t.Fatalf("MTU=%s，小帧期望 %d 字节，大帧期望 %d 包，实际 %v 和 %d 包", tc.mtu, tc.small, tc.video, first, len(second))
		}
		if got := len(audio(media.Frame{Codec: media.CodecAAC, Data: make([]byte, 1000)})); got != tc.audio {
			t.Fatalf("音频 MTU=%s，实际 %d 包，期望 %d 包", tc.audioMTU, got, tc.audio)
		}
	}
}

// configTrack 通过输出自己的轨道工厂选择编码器，避免用例绕开配置读取。
func configTrack(t *testing.T, out *rtspOutput, codec media.CodecID) func(media.Frame) []*rtp.Packet {
	t.Helper()
	tr, err := media.NewFactory().NewTrack(codec, media.TrackParams{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !out.AddTrack(tr) {
		t.Fatal("轨道创建失败", codec)
	}
	return out.encode[media.TrackIndex(tr)]
}

// TestConfigTCPPacketLimit 通过 TCP 分帧入口发送相差一个字节的 RTP 包，确认仅超限包触发重同步。
func TestConfigTCPPacketLimit(t *testing.T) {
	for _, size := range []int{1023, 1024, 1025} {
		env := newTestEnv(t, nil, map[string]string{"rtp.rtpMaxSize": "1"})
		s := newSession(env, false, testSock, testTuple, 0, TrackAll, nil)
		defer s.onClose(nil)
		packet := make([]byte, size)
		copy(packet, []byte{0x80, 96, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1})
		if err := s.onRecv(tcpStream([][]byte{packet})); err != nil {
			t.Fatal(err)
		}
		if s.search.searching != (size > 1024) || s.hasProc.Load() != (size <= 1024) {
			t.Fatalf("%d 字节，重新同步=%t，创建收流对象=%t", size, s.search.searching, s.hasProc.Load())
		}
	}
}

// TestConfigPSPayload 在两档配置下各发匹配和不匹配的 PS，核对回环 UDP 收流后的真实视频轨道。
// 四路都走 PS 回退只说明收流不依赖这个键，不能证明键改变了输出。
func TestConfigPSPayload(t *testing.T) {
	units := h264Units(t)[:30]
	for _, tc := range []struct {
		value string
		pt    uint8
	}{{"96", 96}, {"96", 113}, {"113", 96}, {"113", 113}} {
		value, pt := tc.value, tc.pt
		t.Run(fmt.Sprintf("config%s/pt%d", value, pt), func(t *testing.T) {
			m, env := newManager(t, nil, map[string]string{"rtp_proxy.ps_pt": value, "protocol.enable_audio": "0"})
			if got := env.Config.Snapshot().Get("rtp_proxy.ps_pt"); got != value {
				t.Fatalf("未加载 %s，实际 %s", value, got)
			}
			port := open(t, m, Params{})
			pkts, err := rtptest.PSRTP(units, rtptest.Options{SSRC: 1, PT: pt, FPS: 15})
			if err != nil {
				t.Fatal(err)
			}
			if len(pkts) == 0 || pkts[0][1]&0x7f != pt {
				t.Fatal("生成的 PS 负载类型错误")
			}
			sendUDP(t, port, pkts)
			var tracks []media.Track
			eventually(t, "RTSP 视频轨道登记", func() bool {
				src := env.Registry.Find(media.SchemaRTSP, media.DefaultVhost, "rtp", "live")
				if src == nil {
					return false
				}
				tracks = src.Tracks(true)
				return len(tracks) > 0
			})

			if len(tracks) != 1 || tracks[0].Codec() != media.CodecH264 {
				t.Fatalf("实际轨道 %v", tracks)
			}
			t.Logf("UDP %d 包，单轨 %s", len(pkts), tracks[0].Codec().Name())
		})
	}
}
