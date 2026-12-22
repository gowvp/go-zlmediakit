package webrtc

import (
	"os"
	"slices"
	"testing"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	pionrtp "github.com/pion/rtp"
)

// TestSimulcastFirstPair 按单层重推和多层推流共用的入口回放 H264 首包乱序，确认排序后参数集齐全，首个 IDR 就能让轨道就绪。
func TestSimulcastFirstPair(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/media/h264_320x240_15.h264")
	if err != nil {
		t.Fatal(err)
	}
	var units h264.AnnexB
	if err := units.Unmarshal(raw); err != nil {
		t.Fatal(err)
	}
	for _, order := range [][]uint16{{2, 3, 1, 4}, {2, 1, 3, 4}, {1, 2, 3, 4}} {
		track := media.NewH264Track(nil, nil, nil)
		dec := rtp.NewH264Decoder()
		input := rtp.NewTrack(rtp.DefaultMaxSizeKB, nil)
		var seen []uint16
		var started bool
		input.OnSorted = func(pkt *rtp.Packet) {
			seen = append(seen, pkt.Seq())
			frames, start := dec.Input(pkt)
			started = started || start
			for _, f := range frames {
				if _, err := track.Input(f); err != nil {
					t.Fatal(err)
				}
			}
		}
		entry := manualPushInput(t, input, media.CodecH264)
		for _, seq := range order {
			if err := entry.Input(layerPacket(t, seq, units[seq-1])); err != nil {
				t.Fatal(err)
			}
		}
		entry.onTimer()
		info := track.Info()
		if !slices.Equal(seen, []uint16{1, 2, 3, 4}) || !started || !info.Ready || info.Width != 320 || info.Height != 240 || info.KeyFrames != 1 {
			t.Errorf("输入 %v，排序后 %v，SPS %d 字节，PPS %d 字节，ready=%t，关键帧 %d", order, seen, len(track.SPS()), len(track.PPS()), info.Ready, info.KeyFrames)
		}
	}
}

// layerPacket 用带扩展头的实际 RTP 包覆盖 RID 解复用后的输入，不能把扩展头当成 H264 数据。
func layerPacket(t *testing.T, seq uint16, data []byte) []byte {
	t.Helper()
	pkt := pionrtp.Packet{Header: pionrtp.Header{Version: 2, SequenceNumber: seq, PayloadType: 102, SSRC: 123}, Payload: data}
	if err := pkt.SetExtension(1, []byte("h")); err != nil {
		t.Fatal(err)
	}
	b, err := pkt.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestLayerStartBoundary 验证只有同一帧、同一来源、相邻且倒序的参数集会交换，常规包不增加等待。
func TestLayerStartBoundary(t *testing.T) {
	sps := layerPacket(t, 1, []byte{0x67, 1})
	pps := layerPacket(t, 2, []byte{0x68, 2})
	for _, tc := range []struct {
		name          string
		first, second []byte
		swap, hold    bool
	}{
		{"normal", sps, pps, false, false},
		{"wrap", layerPacket(t, 0, []byte{0x68}), layerPacket(t, 65535, []byte{0x67}), true, true},
		{"duplicate", pps, pps, false, true},
		{"gap", pps, layerPacket(t, 0, []byte{0x67}), false, true},
		{"invalid", []byte{1}, sps, false, false},
		{"incomplete", pps, []byte{1}, false, true},
		{"other", pps, layerPacket(t, 1, []byte{0x65}), false, true},
		{"timestamp", pps, slices.Clone(sps), false, true},
		{"ssrc", pps, slices.Clone(sps), false, true},
		{"pt", pps, slices.Clone(sps), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			switch tc.name {
			case "timestamp":
				tc.second[7]++
			case "ssrc":
				tc.second[11]++
			case "pt":
				tc.second[1]++
			}
			checkLayerStart(t, tc.first, tc.second, tc.swap, tc.hold)
		})
	}
}

// checkLayerStart 模拟复用读取缓冲区，验证暂存数据不会被覆盖且第三包不再参与配对。
func checkLayerStart(t *testing.T, first, second []byte, swap, hold bool) {
	t.Helper()
	var sent [][]byte
	send := layerStart(func(b []byte) error { sent = append(sent, slices.Clone(b)); return nil })
	buf := slices.Clone(first)
	if err := send(buf); err != nil || (len(sent) == 0) != hold {
		t.Fatal(err, len(sent))
	}
	clear(buf)
	if err := send(second); err != nil {
		t.Fatal(err)
	}
	if err := send(first); err != nil {
		t.Fatal(err)
	}
	want := [][]byte{first, second, first}
	if swap {
		want[0], want[1] = want[1], want[0]
	}
	if !slices.EqualFunc(sent, want, slices.Equal[[]byte]) {
		t.Fatal(sent, want)
	}
}

// TestLayerStartWindow 只允许暂存开头同一帧的有限包，下一帧和上限都必须立即释放已有数据。
func TestLayerStartWindow(t *testing.T) {
	for _, nextFrame := range []bool{false, true} {
		var seen []uint16
		send := layerStart(func(raw []byte) error {
			var packet pionrtp.Packet
			if err := packet.Unmarshal(raw); err != nil {
				return err
			}
			seen = append(seen, packet.SequenceNumber)
			return nil
		})
		count := maxLayerStartPackets
		if nextFrame {
			count = 3
		}
		var want []uint16
		for i := range count {
			seq := uint16(i + 2)
			nal := byte(0x06)
			if i == 0 {
				nal = 0x68
			}
			wire := layerPacket(t, seq, []byte{nal, 1})
			if nextFrame && i == count-1 {
				wire[7]++
			}
			if err := send(wire); err != nil {
				t.Fatal(err)
			}
			want = append(want, seq)
			clear(wire)
			if i < count-1 && len(seen) != 0 {
				t.Fatalf("尚未达到释放条件就输出 %v", seen)
			}
		}
		if !slices.Equal(seen, want) {
			t.Fatal(seen, want)
		}
	}
}

// TestPushInputSinglePacket 单层无 RID 的 SPS 和单包关键帧在整理窗口结束时必须立即交给解包器，不能再等第二包。
func TestPushInputSinglePacket(t *testing.T) {
	for _, nal := range []byte{0x67, 0x65} {
		input := rtp.NewTrack(rtp.DefaultMaxSizeKB, nil)
		var seen []uint16
		input.OnSorted = func(pkt *rtp.Packet) { seen = append(seen, pkt.Seq()) }
		pkt := pionrtp.Packet{Header: pionrtp.Header{
			Version: 2, Marker: true, SequenceNumber: 1, PayloadType: 102, SSRC: 123,
		}, Payload: []byte{nal, 1}}
		raw, err := pkt.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		entry := manualPushInput(t, input, media.CodecH264)
		if err := entry.Input(raw); err != nil {
			t.Fatal(err)
		}
		entry.onTimer()
		if !slices.Equal(seen, []uint16{1}) {
			t.Fatalf("NAL %x 整理窗口结束后应立即输出一次，实际 %v", nal, seen)
		}
	}
}
