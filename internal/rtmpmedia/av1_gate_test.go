package rtmpmedia

import (
	"bytes"
	"encoding/hex"
	"math"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// tests/test_av1_rtmp.cpp 的 libaom 2560×1440 真帧，首帧带可选的时间分隔符。
const (
	gateAV1Key    = "12000a0c00000062ea7fecfb95f200803233100085a000008000200c58f6de6dde4989ff832ffe1dbcaea584f44d6e528c552631c8ae61c48bc4561172a7963fac64cd2d7d"
	gateAV1Inter  = "12003224300380800000468a20000090000800fbc4ef4f40dc1b8975fc537624dc4d9213db48b1c0"
	gateAV1Config = "810c0c000a0c00000062ea7fecfb95f20080"
)

// gateSink 记录解包后的帧，用于检查负载边界及时间戳，不用同一编码器回解。
type gateSink struct {
	collectSink
	frames []media.Frame
}

// OnFrame 保留输入顺序，便于发现丢帧和重复。
func (s *gateSink) OnFrame(f media.Frame) error { s.frames = append(s.frames, f); return nil }

// gateBytes 解开固定测试数据，避免手写字节导致样片丢失。
func gateBytes(t *testing.T, s string) []byte {
	t.Helper()
	p, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// gateInput 给桥接层送入指定布局的视频包，让发现和配置信息走真实解包流程。
func gateInput(t *testing.T, d *Demuxer, ts uint32, head string, data []byte) {
	t.Helper()
	if err := d.InputRtmp(&rtmp.Packet{Type: rtmp.TypeVideo, Payload: append([]byte(head), data...), Timestamp: ts}); err != nil {
		t.Fatal(err)
	}
}

// checkAV1Dimensions 检查已学习的尺寸不会因截断帧和无尺寸配置丢失。
func checkAV1Dimensions(t *testing.T, tr media.Track) {
	t.Helper()
	if info := tr.Info(); !tr.Ready() || info.Width != 2560 || info.Height != 1440 {
		t.Fatalf("AV1 宽高不符 %+v", info)
	}
}

// TestAV1RTMP 对应上游门禁的编码发现、可选分隔符、旧布局及完整载荷检查。
func TestAV1RTMP(t *testing.T) {
	key, inter, cfg := gateBytes(t, gateAV1Key), gateBytes(t, gateAV1Inter), gateBytes(t, gateAV1Config)
	for _, tc := range []struct {
		name, head string
		data       []byte
	}{
		{"coded", "\x91av01", key}, {"withoutDelimiter", "\x91av01", key[2:]}, {"codedX", "\x93av01", key},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sink := &gateSink{}
			d := NewDemuxer(Config{}, sink, nil)
			gateInput(t, d, 0, "\x90????", cfg)
			if len(sink.tracks) != 0 {
				t.Fatal("未知编码创建了轨道")
			}
			if tc.name != "codedX" {
				gateInput(t, d, 0, "\x90av01", cfg)
				if len(sink.tracks) != 1 {
					t.Fatal("未识别 AV1 配置")
				}
				checkAV1Dimensions(t, sink.tracks[0])
			}
			gateInput(t, d, 100, tc.head, tc.data)
			gateInput(t, d, 117, "\xa1av01", inter)
			if len(sink.tracks) != 1 || sink.tracks[0].Codec() != media.CodecAV1 || len(sink.frames) != 2 {
				t.Fatalf("轨道或帧数不符 %+v", sink)
			}
			checkAV1Dimensions(t, sink.tracks[0])
			for i, f := range sink.frames {
				if !bytes.Equal(f.Data, [][]byte{tc.data, inter}[i]) || f.DTS != uint64(100+i*17) || f.PTS != f.DTS {
					t.Fatalf("帧被改写 %+v", f)
				}
			}
		})
	}
}

// TestAV1RTMPConfig 校验重复序列头、无尺寸替换配置和畸形数据后的保留行为。
func TestAV1RTMPConfig(t *testing.T) {
	key, cfg := gateBytes(t, gateAV1Key), gateBytes(t, gateAV1Config)
	for _, replace := range [][]byte{cfg[:4], append(bytes.Clone(cfg[:4]), gateBytes(t, "2a060103e8019080")...)} {
		sink := &gateSink{}
		d := NewDemuxer(Config{}, sink, nil)
		gateInput(t, d, 0, "\x90av01", replace)
		if len(sink.tracks) != 1 || sink.tracks[0].Ready() {
			t.Fatal("没有序列头不能产生尺寸")
		}
		tr := sink.tracks[0]
		extra := tr.(*media.AV1Track)
		gateInput(t, d, 0, "\x90av01", cfg)
		if !bytes.Equal(extra.ExtraData(), cfg) {
			t.Fatal("av1C 配置回读不符")
		}
		for i := range 200 {
			gateInput(t, d, uint32(i*17), "\x91av01", key)
		}
		gateInput(t, d, 3900, "\x90av01", []byte{0x81})
		gateInput(t, d, 4000, "\x91av01", gateBytes(t, "0a0c0000"))
		if !bytes.Equal(extra.ExtraData(), cfg) {
			t.Fatalf("av1C 重复或被覆盖 %x", extra.ExtraData())
		}
		gateInput(t, d, 4017, "\x90av01", replace)
		gateInput(t, d, 4034, "\xa1av01", gateBytes(t, gateAV1Inter))
		checkAV1Dimensions(t, tr)
		clone := *tr.(*media.AV1Track)
		checkAV1Dimensions(t, &clone)
		if len(replace) == 4 {
			replace = nil
		}
		if !bytes.Equal(extra.ExtraData(), replace) {
			t.Fatalf("无序列头的合法替换配置不符 %x", extra.ExtraData())
		}
	}
}

// TestAV1RTMPTruncated 遍历所有增强头截断位置，拒绝时必须保持已有轨道状态。
func TestAV1RTMPTruncated(t *testing.T) {
	for _, ready := range []bool{false, true} {
		sink := &gateSink{}
		d := NewDemuxer(Config{}, sink, nil)
		if ready {
			gateInput(t, d, 0, "\x90av01", gateBytes(t, gateAV1Config))
			if len(sink.tracks) != 1 {
				t.Fatal("未识别 AV1 配置")
			}
		}
		for _, head := range []string{"\x90av01", "\x91av01", "\x93av01"} {
			for n := 0; n <= len(head); n++ {
				if err := d.InputRtmp(&rtmp.Packet{Type: rtmp.TypeVideo, Payload: []byte(head[:n])}); err == nil {
					t.Fatalf("截断头被接受 %x", head[:n])
				}
				if ready {
					checkAV1Dimensions(t, sink.tracks[0])
				} else if len(sink.tracks) > 0 {
					t.Fatal("截断头创建了轨道")
				}
			}
		}
	}
}

// TestAV1RTMPFPS 确认无效帧率不伪造默认值，分数帧率进入轨道和复用元数据时仍有精度。
func TestAV1RTMPFPS(t *testing.T) {
	for _, v := range []any{nil, "60", 0.0, -1.0, math.Inf(1), math.NaN(), 60.0, 60000.0 / 1001.0} {
		sink := &gateSink{}
		d := NewDemuxer(Config{}, sink, nil)
		if !d.LoadMetaData(rtmp.Object{"videocodecid": float64(0x61763031), "framerate": v}) || len(sink.tracks) != 1 {
			t.Fatalf("帧率 %v 未能建轨", v)
		}
		gateInput(t, d, 0, "\x90av01", gateBytes(t, gateAV1Config))
		gateInput(t, d, 100, "\x91av01", gateBytes(t, gateAV1Key))
		want := 0.0
		if f, ok := v.(float64); ok && f > 0 && !math.IsInf(f, 0) {
			want = f
		}
		meta := map[string]any{}
		addTrackToMeta(meta, sink.tracks[0], true)
		clone := *sink.tracks[0].(*media.AV1Track)
		if math.Abs(clone.FrameRate()-want) > 0.001 {
			t.Fatalf("轨道副本帧率不符 %v", clone.FrameRate())
		}
		got, ok := meta["framerate"].(float64)
		if ok != (want > 0) || math.Abs(got-want) > 0.001 {
			t.Fatalf("帧率 %v 得到 %v", v, got)
		}
	}
}

// TestAV1RTMPLayouts 按上游门禁直接比较三种编码的增强头与传统头，避免同一个错误被编解码抵消。
func TestAV1RTMPLayouts(t *testing.T) {
	for i, name := range []string{"av01", "vp08", "vp09"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body := []byte{1, 2, 3, 4, 5, 6}
			if i == 0 {
				body = []byte{0x1a, 1, 0x80}
			}
			sink := &gateSink{}
			d := NewDemuxer(Config{}, sink, nil)
			for _, prefix := range []string{"", "\x00\x00\x11", "\xff\xff\xef"} {
				data := append([]byte(prefix), body...)
				gateInput(t, d, 100, "\x91"+name, data)
				if len(sink.frames) != 1 {
					t.Fatalf("应收到一帧，实际 %d", len(sink.frames))
				}
				f := sink.frames[0]
				if !bytes.Equal(f.Data, data) || f.DTS != 100 || f.PTS != 100 {
					t.Fatalf("增强头误读 CTS %+v", f)
				}
				sink.frames = nil
			}
			classic := &gateSink{}
			b := byte(0x2d + i)
			gateInput(t, NewDemuxer(Config{}, classic, nil), 100, string([]byte{b, 1, 0, 0, 17}), body)
			if len(classic.frames) != 1 || !bytes.Equal(classic.frames[0].Data, body) || classic.frames[0].DTS != 100 || classic.frames[0].PTS != 117 {
				t.Fatalf("传统头时间错误 %+v", classic.frames)
			}
			checkGateLayouts(t, classic.tracks[0], name, b, body)
		})
	}
}

// checkGateLayouts 比较带正负偏移的完整输出，增强头直接取显示时间，传统头保留解码时间。
func checkGateLayouts(t *testing.T, tr media.Track, name string, b byte, body []byte) {
	t.Helper()
	for _, tc := range []struct {
		enhanced bool
		pts, ts  uint64
		head     string
	}{
		{true, 117, 117, "\xa1" + name},
		{false, 83, 100, string([]byte{b, 1, 255, 255, 239})},
		{false, 100, 100, string([]byte{b, 1, 0, 0, 0})},
		{false, 117, 100, string([]byte{b, 1, 0, 0, 17})},
	} {
		var got *rtmp.Packet
		m := NewMuxer(Config{Enhanced: tc.enhanced}, func(p *rtmp.Packet) { got = p })
		m.OnTrack(tr)
		if err := m.OnFrame(media.Frame{Codec: tr.Codec(), Data: body, DTS: 100, PTS: tc.pts}); err != nil {
			t.Fatal(err)
		}
		if got == nil || uint64(got.Timestamp) != tc.ts || !bytes.Equal(got.Payload, append([]byte(tc.head), body...)) {
			t.Fatalf("显示时间 %d，输出错误 %+v", tc.pts, got)
		}
	}
}
