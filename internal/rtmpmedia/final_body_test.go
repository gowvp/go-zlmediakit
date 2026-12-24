package rtmpmedia

import (
	"bytes"
	"encoding/binary"
	"os"
	"testing"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// finalBodyTrack 选择已知金样的真实参数集、IDR和P帧。
func finalBodyTrack(codec media.CodecID) (media.Track, []byte, []byte) {
	if codec == media.CodecH265 {
		return media.NewH265Track(w.H265VPS(), w.H265SPS(), w.H265PPS(), nil), w.H265IDR(), w.H265P()
	}
	return media.NewH264Track([]byte{0x67, 0x42, 0xc0, 0x0a, 0xd9, 0x04, 0x7b, 0x01, 0x10, 0, 0, 3, 0, 0x10, 0, 0, 3, 3, 0x20, 0xf1, 0x22, 0x64, 0x80}, []byte{0x68, 0xcb, 0x83, 0xcb, 0x20}, nil), w.H264Key()[9:], w.H264Inter()[9:]
}

// finalBodyEncoder 创建旧、新测试共同使用的传统或扩展头视频封包器。
func finalBodyEncoder(track media.Track, enhanced bool, out func(*rtmp.Packet)) rtmpVideoEncoder {
	if v, ok := track.(*media.H265Track); ok {
		return newH265Encoder(v, enhanced, out)
	}
	return newH264Encoder(track.(*media.H264Track), enhanced, out)
}

// finalBodyFrame 用不变真实NAL构造多个RTP分片，覆盖Frame的延迟物化路径。
func finalBodyFrame(codec media.CodecID, dts, pts uint64, nal []byte) media.Frame {
	h := 1
	if codec == media.CodecH265 {
		h = 2
	}
	var header [2]byte
	copy(header[:], nal[:h])
	mid := h + (len(nal)-h)/2
	f := media.NewFragmentedNAL(codec, pts, header, h, [][]byte{nal[h:mid], nal[mid:]}, len(nal))
	f.DTS = dts
	return f
}

// oldVideoBody 以固定原包格式独立构造期望值，覆盖正负CTS、传统和FourCC扩展头。
func oldVideoBody(codec media.CodecID, enhanced, key bool, cts int32, nals [][]byte) []byte {
	ft := byte(2)
	if key {
		ft = 1
	}
	var body []byte
	if enhanced {
		body = []byte{0x80 | ft<<4 | 1, 'a', 'v', 'c', '1'}
		if codec == media.CodecH265 {
			copy(body[1:5], []byte("hvc1"))
		}
	} else {
		c := byte(7)
		if codec == media.CodecH265 {
			c = 12
		}
		body = []byte{ft<<4 | c, 1}
	}
	body = append(body, byte(cts>>16), byte(cts>>8), byte(cts))
	for _, nal := range nals {
		body = binary.BigEndian.AppendUint32(body, uint32(len(nal)))
		body = append(body, nal...)
	}
	return body
}

// TestRTMPFinalBodyExact 覆盖真实H264/H265的多NAL、分片、标准填充、CTS和精准body容量。
func TestRTMPFinalBodyExact(t *testing.T) {
	for _, codec := range []media.CodecID{media.CodecH264, media.CodecH265} {
		for _, enhanced := range []bool{false, true} {
			t.Run(map[media.CodecID]string{media.CodecH264: "H264", media.CodecH265: "H265"}[codec]+map[bool]string{false: "/legacy", true: "/enhanced"}[enhanced], func(t *testing.T) {
				checkFinalBody(t, codec, enhanced)
			})
		}
	}
}

// checkFinalBody 检查序列头、完整AU边界、每包字节及底层容量均保持预期。
// 允许超长：同一真实多NAL输入的序列头、合成偏移和两包字节需要连续验证。
func checkFinalBody(t *testing.T, codec media.CodecID, enhanced bool) {
	t.Helper()
	track, key, inter := finalBodyTrack(codec)
	var packets []*rtmp.Packet
	e := finalBodyEncoder(track, enhanced, func(p *rtmp.Packet) { packets = append(packets, p) })
	e.MakeConfig()
	config := track.(interface{ ConfigFrames() []media.Frame }).ConfigFrames()
	var nals [][]byte
	for _, f := range config {
		f.DTS, f.PTS = 100, 120
		nals = append(nals, f.Payload())
		if err := e.Input(f); err != nil {
			t.Fatal(err)
		}
	}
	nals = append(nals, key)
	if err := e.Input(finalBodyFrame(codec, 100, 120, key)); err != nil {
		t.Fatal(err)
	}
	if codec == media.CodecH264 {
		filler := bytes.Repeat([]byte{0xff}, 4096)
		filler[0], filler[len(filler)-1] = 12, 0x80
		nals = append(nals, filler)
		if err := e.Input(finalBodyFrame(codec, 100, 120, filler)); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Input(finalBodyFrame(codec, 140, 130, inter)); err != nil {
		t.Fatal(err)
	}
	e.Flush()
	if len(packets) != 3 || !packets[0].IsConfigFrame() {
		t.Fatalf("序列头或AU边界错误: %d", len(packets))
	}
	checkSequenceHeader(t, track, enhanced, packets[0])
	want := [][]byte{oldVideoBody(codec, enhanced, true, 20, nals), oldVideoBody(codec, enhanced, false, -10, [][]byte{inter})}
	for i, p := range packets[1:] {
		if !bytes.Equal(p.Payload, want[i]) || p.Timestamp != uint32(100+i*40) || p.IsVideoKeyFrame() != (i == 0) {
			t.Fatalf("实际媒体包不一致 i=%d", i)
		}
		if cap(p.Payload) != len(p.Payload) {
			t.Errorf("最终body保留额外容量 len=%d cap=%d", len(p.Payload), cap(p.Payload))
		}
	}
}

// checkSequenceHeader 检查最终body优化没有改变编码器原有序列头字节。
func checkSequenceHeader(t *testing.T, track media.Track, enhanced bool, p *rtmp.Packet) {
	t.Helper()
	c, four := byte(7), "avc1"
	if track.Codec() == media.CodecH265 {
		c, four = 12, "hvc1"
	}
	header := []byte{0x10 | c, 0, 0, 0, 0}
	if enhanced {
		header = append([]byte{0x90}, []byte(four)...)
	}
	extra := track.(interface{ ExtraData() []byte }).ExtraData()
	if !bytes.Equal(p.Payload, append(header, extra...)) || p.Timestamp != 0 {
		t.Fatal("编码序列头改变")
	}
}

// TestFinalBodySharedFrames 两个输出同时封装同一不可变分片，各自最终body不得互相污染。
func TestFinalBodySharedFrames(t *testing.T) {
	track, key, inter := finalBodyTrack(media.CodecH264)
	frames := []media.Frame{finalBodyFrame(media.CodecH264, 100, 120, key), finalBodyFrame(media.CodecH264, 140, 130, inter)}
	ch := make(chan []*rtmp.Packet, 2)
	for _, enhanced := range []bool{false, true} {
		go func() {
			var packets []*rtmp.Packet
			e := finalBodyEncoder(track, enhanced, func(p *rtmp.Packet) { packets = append(packets, p) })
			for _, f := range frames {
				if err := e.Input(f); err != nil {
					t.Error(err)
				}
			}
			e.Flush()
			ch <- packets
		}()
	}
	for range 2 {
		packets := <-ch
		if len(packets) != 2 {
			t.Fatal("共享帧输出数量不正确")
		}
		enhanced := packets[0].Payload[0]&0x80 != 0
		if !bytes.Equal(packets[0].Payload, oldVideoBody(media.CodecH264, enhanced, true, 20, [][]byte{key})) || !bytes.Equal(packets[1].Payload, oldVideoBody(media.CodecH264, enhanced, false, -10, [][]byte{inter})) {
			t.Fatal("不可变共享媒体字节改变")
		}
	}
}

var finalBodyBenchPacket *rtmp.Packet
var finalBodyBenchChecksum uint64

// BenchmarkRTMPFinalBodyFixture 使用实际压力FLV中第一个完整GOP。环境未指定时跳过，不引入外部测试资产。
func BenchmarkRTMPFinalBodyFixture(b *testing.B) {
	path := os.Getenv("GO_ZLM_BENCH_FLV")
	if path == "" {
		b.Skip("GO_ZLM_BENCH_FLV 未指定")
	}
	frames, bytesIn := readFinalBodyFixture(b, path)
	track, key, inter := finalBodyTrack(media.CodecH264)
	if len(key) == 0 || len(inter) == 0 {
		b.Fatal("金样轨道缺少原媒体")
	}
	e := finalBodyEncoder(track, false, func(p *rtmp.Packet) {
		finalBodyBenchPacket = p
		finalBodyBenchChecksum += uint64(p.Payload[len(p.Payload)-1]) + uint64(p.Timestamp)
	})
	b.ReportAllocs()
	b.SetBytes(int64(bytesIn))
	for b.Loop() {
		for _, f := range frames {
			if err := e.Input(f); err != nil {
				b.Fatal(err)
			}
		}
		e.Flush()
	}
}

// readFinalBodyFixture 从真实FLV读取一个完整H264 GOP并保留实际多NAL、时间戳及合成偏移。
func readFinalBodyFixture(b *testing.B, path string) (frames []media.Frame, total int) {
	b.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		b.Fatal(err)
	}
	for off := int(binary.BigEndian.Uint32(data[5:9])) + 4; off+11 <= len(data); {
		typ := data[off] & 31
		n := int(data[off+1])<<16 | int(data[off+2])<<8 | int(data[off+3])
		dts := uint64(data[off+4])<<16 | uint64(data[off+5])<<8 | uint64(data[off+6]) | uint64(data[off+7])<<24
		start := off + 11
		off = start + n + 4
		if off > len(data) {
			break
		}
		body := data[start : start+n]
		if typ != 9 || len(body) < 5 || body[1] != 1 {
			continue
		}
		if body[0]>>4 == 1 && len(frames) > 0 {
			break
		}
		if len(frames) == 0 && body[0]>>4 != 1 {
			continue
		}
		pts := uint64(int64(dts) + int64(readCTS24(body[2:5])))
		splitNALUSize(body[5:], func(unit []byte) {
			if len(unit) <= 4 {
				return
			}
			frames = append(frames, media.NewLengthPrefixedNAL(media.CodecH264, dts, pts, unit))
			total += len(unit)
		})
	}
	if len(frames) < 20 {
		b.Fatalf("完整GOP不足 %d", len(frames))
	}
	return
}
