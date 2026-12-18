package rtptest

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/mpegps"
)

// fakeUnits 造 n 个最小的接入单元：第一个带 IDR（NAL 类型 5），其余是普通 slice（NAL 类型 1）。
func fakeUnits(n int) [][]byte {
	out := make([][]byte, n)
	for i := range out {
		nalType := byte(0x41)
		if i == 0 {
			nalType = 0x65
		}
		out[i] = []byte{0, 0, 0, 1, nalType, 0x88, 0x84, byte(i)}
	}
	return out
}

// rtpHeader 解析一个 RTP 包的序号、时间戳和 marker；负载从第 12 字节起。
func rtpHeader(p []byte) (seq uint16, stamp uint32, marker bool) {
	return binary.BigEndian.Uint16(p[2:]), binary.BigEndian.Uint32(p[4:]), p[1]&0x80 != 0
}

// TestPSRTP_videoOnly 只有视频时：每个单元恰好一个 marker，序号连续，时间戳按帧率递增。
func TestPSRTP_videoOnly(t *testing.T) {
	pkts, err := PSRTP(fakeUnits(5), Options{SSRC: 7, FPS: 15, StartSeq: 100})
	if err != nil {
		t.Fatal(err)
	}
	markers := 0
	var lastStamp uint32
	for i, p := range pkts {
		seq, stamp, marker := rtpHeader(p)
		if seq != uint16(100+i) {
			t.Fatalf("第 %d 个包的序号 = %d, 想要 %d", i, seq, 100+i)
		}
		if stamp < lastStamp {
			t.Fatalf("时间戳倒退：%d -> %d", lastStamp, stamp)
		}
		lastStamp = stamp
		if marker {
			markers++
		}
	}
	if markers != 5 {
		t.Fatalf("marker 个数 = %d, 想要 5", markers)
	}
	if lastStamp != 4*clock/15 {
		t.Fatalf("最后一帧时间戳 = %d, 想要 %d", lastStamp, 4*clock/15)
	}
}

// TestPSRTP_audio 带音频时：音频帧按间隔交织在视频帧之间，整体时间戳不倒退，每个音频帧一个 PES。
func TestPSRTP_audio(t *testing.T) {
	const frames = 30
	pkts, err := PSRTP(fakeUnits(frames), Options{
		SSRC: 9, FPS: 15,
		Audio: &Audio{Stream: mpegps.StreamG711A, FrameBytes: 160, IntervalMs: 20, Fill: 0xD5},
	})
	if err != nil {
		t.Fatal(err)
	}
	markers := 0
	var lastStamp uint32
	var all bytes.Buffer
	for _, p := range pkts {
		_, stamp, marker := rtpHeader(p)
		if stamp < lastStamp {
			t.Fatalf("时间戳倒退：%d -> %d", lastStamp, stamp)
		}
		lastStamp = stamp
		if marker {
			markers++
		}
		all.Write(p[12:])
	}
	// 最后一个视频帧在 (frames-1)*6000，音频每 1800 一帧：0..96 共 97 帧。
	const audioFrames = 97
	if markers != frames+audioFrames {
		t.Fatalf("marker 个数 = %d, 想要 %d", markers, frames+audioFrames)
	}
	if n := bytes.Count(all.Bytes(), []byte{0, 0, 1, 0xC0}); n != audioFrames {
		t.Fatalf("音频 PES 个数 = %d, 想要 %d", n, audioFrames)
	}
}

// TestPSRTP_audioDeterministic 同样的参数生成同样的字节：黑盒对照要给两个服务喂同一份数据。
func TestPSRTP_audioDeterministic(t *testing.T) {
	o := Options{SSRC: 1, FPS: 15, Audio: &Audio{Stream: mpegps.StreamG711U, FrameBytes: 80, IntervalMs: 10, Fill: 0xFF}}
	a, err := PSRTP(fakeUnits(8), o)
	if err != nil {
		t.Fatal(err)
	}
	b, err := PSRTP(fakeUnits(8), o)
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != len(b) {
		t.Fatalf("两次包数不同：%d vs %d", len(a), len(b))
	}
	for i := range a {
		if !bytes.Equal(a[i], b[i]) {
			t.Fatalf("第 %d 个包不同", i)
		}
	}
}

// TestPSRTP_audioOnly 没有视频单元时按 Count 生成纯音频流：每个音频帧一个 marker，时间戳按间隔递增。
func TestPSRTP_audioOnly(t *testing.T) {
	pkts, err := PSRTP(nil, Options{SSRC: 3, Audio: &Audio{Stream: mpegps.StreamG711A, FrameBytes: 160, IntervalMs: 20, Fill: 0xD5, Count: 10}})
	if err != nil {
		t.Fatal(err)
	}
	markers := 0
	var lastStamp uint32
	for _, p := range pkts {
		_, stamp, marker := rtpHeader(p)
		if stamp < lastStamp {
			t.Fatalf("时间戳倒退：%d -> %d", lastStamp, stamp)
		}
		lastStamp = stamp
		if marker {
			markers++
		}
	}
	if markers != 10 || lastStamp != 9*20*90 {
		t.Fatalf("marker = %d（想要 10），最后时间戳 = %d（想要 %d）", markers, lastStamp, 9*20*90)
	}
}

// TestTCPFrame TCP 封装在 RTP 包前面加 2 字节大端长度，后面原样跟着包本身。
func TestTCPFrame(t *testing.T) {
	pkt := bytes.Repeat([]byte{0xAB}, 300)
	got := TCPFrame(pkt)
	if len(got) != 302 || got[0] != 0x01 || got[1] != 0x2C || !bytes.Equal(got[2:], pkt) {
		t.Fatalf("TCPFrame 结果不对: 前缀 % x, 总长 %d", got[:2], len(got))
	}
}

// TestPSRTP_empty 没有单元时返回错误，而不是空结果。
func TestPSRTP_empty(t *testing.T) {
	if _, err := PSRTP(nil, Options{}); err == nil {
		t.Fatal("没有单元应该报错")
	}
}

// TestPSRTP_badAudioStream 音频流类型不被 PS 封装支持时返回错误。
func TestPSRTP_badAudioStream(t *testing.T) {
	_, err := PSRTP(fakeUnits(2), Options{Audio: &Audio{Stream: 0x7777, FrameBytes: 10, IntervalMs: 20}})
	if err == nil {
		t.Fatal("不支持的音频流类型应该报错")
	}
}
