package webrtc

import (
	"bytes"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/pion/sdp/v3"
	pion "github.com/pion/webrtc/v4"
)

// sliceTrack 只启用预览配置里的低延迟路径，其他参数使用真实 WebRTC 打包器的默认值。
func sliceTrack(t *testing.T) *playTrack {
	t.Helper()
	tr := &playTrack{codec: media.CodecH264, playback: true, lowLatency: true, immediate: true, plan: sdp.Codec{ClockRate: 90000, PayloadType: 96}}
	if err := tr.packetizer(config.New().Snapshot()); err != nil {
		t.Fatal(err)
	}
	return tr
}

// TestH264SliceMarkers 对同一时戳下的单包和 FU-A 分片逐一核对，只允许最后一片结束画面。
func TestH264SliceMarkers(t *testing.T) {
	for _, typ := range []byte{0x41, 0x65} {
		tr := sliceTrack(t)
		large := append([]byte{typ, 0x80}, bytes.Repeat([]byte{0x55}, 3000)...)
		var got []*rtp.Packet
		for _, nal := range [][]byte{large, {typ, 0x32}, {typ, 0x18}} {
			got = append(got, tr.encode(media.Frame{Codec: media.CodecH264, PTS: 100, Data: nal})...)
		}
		got = append(got, tr.encode(media.Frame{Codec: media.CodecH264, PTS: 167, Data: []byte{0x41, 0x80}})...)
		if len(got) != 5 {
			t.Fatalf("上一帧应发 5 包，实得 %d", len(got))
		}
		for i, p := range got {
			if p.Stamp() != 9000 || p.Seq() != uint16(i+1) || p.Mark() != (i == len(got)-1) {
				t.Fatalf("序号 %d 时间戳 %d Marker=%t，只有同帧末包能结束画面", p.Seq(), p.Stamp(), p.Mark())
			}
		}
	}
}

// TestH264Tail 验证单片、同时间戳下一张图像、末帧和重复刷新，避免等不到下一张图像时丢尾帧。
func TestH264Tail(t *testing.T) {
	tr := sliceTrack(t)
	single := media.Frame{Codec: media.CodecH264, PTS: 100, Data: []byte{0x41, 0x80}}
	if len(tr.encode(single)) != 0 {
		t.Fatal("首片不应提前结束画面")
	}
	for i, pkts := range [][]*rtp.Packet{tr.encode(single), tr.flushH264()} {
		if len(pkts) != 1 || !pkts[0].Mark() || pkts[0].Seq() != uint16(i+1) || pkts[0].Stamp() != 9000 {
			t.Fatalf("第 %d 张图像没有独立结束", i+1)
		}
	}
	if len(tr.flushH264()) != 0 {
		t.Fatal("重复刷新不能重发末帧")
	}
}

// TestH264TailDelivery 在只收到一片且没有下一帧时触发播放循环的刷新，核对末片已交到发送轨道。
func TestH264TailDelivery(t *testing.T) {
	tr := sliceTrack(t)
	local, err := pion.NewTrackLocalStaticRTP(pion.RTPCodecCapability{MimeType: pion.MimeTypeH264, ClockRate: 90000}, "video", "test")
	if err != nil {
		t.Fatal(err)
	}
	tr.local = local
	p := player{outputs: []*playTrack{tr}}
	if err := tr.write(media.Frame{Codec: media.CodecH264, PTS: 100, Data: []byte{0x41, 0x80}}); err != nil {
		t.Fatal(err)
	}
	if tr.started || !p.flushSlices() || !tr.started || len(tr.flushH264()) != 0 {
		t.Fatal("单切片末帧没有及时送出")
	}
}

// TestH264PublishImmediate 主动推流不使用浏览器播放的收尾逻辑，必须保持原有立即出包行为。
func TestH264PublishImmediate(t *testing.T) {
	tr := &playTrack{codec: media.CodecH264, lowLatency: true, immediate: true, plan: sdp.Codec{ClockRate: 90000, PayloadType: 96}}
	if err := tr.packetizer(config.New().Snapshot()); err != nil {
		t.Fatal(err)
	}
	pkts := tr.encode(media.Frame{Codec: media.CodecH264, PTS: 100, Data: []byte{0x41, 0x80}})
	if tr.flushH264 != nil || len(pkts) != 1 || !pkts[0].Mark() {
		t.Fatal("主动推流不应等待其他切片")
	}
}
