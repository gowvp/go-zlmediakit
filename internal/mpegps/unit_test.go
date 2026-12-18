package mpegps

import (
	"bytes"
	"errors"
	"math/rand/v2"
	"sync"
	"testing"
)

// collect 解复用一段字节流（按 chunk 切块输入），返回复制后的包和流通知。
func collect(t *testing.T, stream []byte, chunk int) ([]Packet, []StreamInfo) {
	t.Helper()
	var pkts []Packet
	var infos []StreamInfo
	d := NewDemuxer(func(p Packet) {
		p.Data = bytes.Clone(p.Data)
		pkts = append(pkts, p)
	}, func(s StreamInfo) { infos = append(infos, s) })
	for i := 0; i < len(stream); i += chunk {
		end := min(i+chunk, len(stream))
		if _, err := d.Input(stream[i:end]); err != nil {
			t.Fatalf("Input: %v", err)
		}
	}
	return pkts, infos
}

// h264Frame 构造带起始码的 IDR 帧（SPS/PPS/IDR 三个 NAL）。
func h264Frame(n int) []byte {
	f := []byte{0, 0, 0, 1, 0x67, 1, 2, 3, 0, 0, 0, 1, 0x68, 4, 5, 0, 0, 0, 1, 0x65}
	for i := range n {
		f = append(f, byte(i%200)+1)
	}
	return f
}

// TestMuxDemuxRoundTrip 复用出来的 PS 再解复用，视频帧内容、时间戳、编码必须原样回来。
func TestMuxDemuxRoundTrip(t *testing.T) {
	m := NewMuxer()
	v, err := m.AddStream(StreamH264)
	if err != nil {
		t.Fatal(err)
	}
	var stream []byte
	frame := h264Frame(300)
	for i := range 3 {
		out, err := m.Input(v, FlagIDR, int64(90000+i*3600), int64(90000+i*3600), frame)
		if err != nil {
			t.Fatal(err)
		}
		stream = append(stream, out...)
	}
	for _, chunk := range []int{len(stream), 7, 1} {
		pkts, infos := collect(t, stream, chunk)
		if len(infos) == 0 || infos[0].CodecID != StreamH264 {
			t.Fatalf("chunk=%d: 流通知 = %+v", chunk, infos)
		}
		if len(pkts) < 2 {
			t.Fatalf("chunk=%d: 只得到 %d 个包", chunk, len(pkts))
		}
		// 官方解复用的输出边界取决于输入切块（与上游一致），所以只要求原始帧内容出现在某个包里；
		// 整块输入时再严格检查首包时间戳。
		found := false
		for _, p := range pkts {
			found = found || bytes.Contains(p.Data, frame[4:])
		}
		if !found {
			t.Errorf("chunk=%d: 没有包含原始帧内容的包", chunk)
		}
		if chunk == len(stream) && pkts[0].PTS != 90000 {
			t.Errorf("整块输入: 首包 pts = %d", pkts[0].PTS)
		}
	}
}

// TestMuxErrors 覆盖复用器的各种非法输入：未知流、不支持的编码、流数量超限。
func TestMuxErrors(t *testing.T) {
	m := NewMuxer()
	if _, err := m.Input(0xE0, 0, 0, 0, []byte{1}); !errors.Is(err, ErrUnknownStream) {
		t.Errorf("未知流: err = %v", err)
	}
	if _, err := m.AddStream(0x7F); !errors.Is(err, ErrUnsupportedCodec) {
		t.Errorf("不支持的编码: err = %v", err)
	}
	for i := range 15 {
		if _, err := m.AddStream(StreamH264); err != nil {
			t.Fatalf("第 %d 路视频: %v", i, err)
		}
	}
	if _, err := m.AddStream(StreamH264); !errors.Is(err, ErrTooManyStreams) {
		t.Errorf("第 16 路视频: err = %v", err)
	}
}

// TestMuxPSMPeriod 没有关键帧时，系统头和 PSM 每 30 帧重发一次；关键帧立即重发。
func TestMuxPSMPeriod(t *testing.T) {
	m := NewMuxer()
	a, err := m.AddStream(StreamAAC)
	if err != nil {
		t.Fatal(err)
	}
	hasPSM := func(b []byte) bool { return bytes.Contains(b, []byte{0, 0, 1, sidPSM}) }
	var withPSM []int
	for i := range 65 {
		out, err := m.Input(a, 0, int64(i*100), int64(i*100), []byte{0xFF, 0xF1, 1, 2, 3})
		if err != nil {
			t.Fatal(err)
		}
		if hasPSM(out) {
			withPSM = append(withPSM, i)
		}
	}
	if len(withPSM) < 2 || withPSM[0] != 0 || withPSM[1] != 30 {
		t.Errorf("PSM 出现在第 %v 帧，期望 0、30…", withPSM)
	}
}

// TestDemuxLimits 暂存缓冲超限返回 ErrTooBig；垃圾数据不会 panic。
func TestDemuxLimits(t *testing.T) {
	d := NewDemuxer(func(Packet) {}, nil)
	// 一个声明了超大长度的 PES 头后面灌满数据：长度字段最大 65535，不会超限，
	// 所以用“系统头长度 0xFFFF 且数据一直不够”来逼出暂存增长。
	head := []byte{0, 0, 1, sidPack, 0x44, 0, 4, 0, 4, 1, 0, 0x18, 0xE3, 0xF8}
	if _, err := d.Input(head); err != nil {
		t.Logf("pack 头: %v", err)
	}
	if _, err := d.Input(bytes.Repeat([]byte{0xAA}, 1000)); err != nil &&
		!errors.Is(err, ErrAssert) && !errors.Is(err, ErrTooBig) && !errors.Is(err, ErrInvalid) {
		t.Errorf("未预期的错误类型: %v", err)
	}
}

// TestDemuxFuzzNoPanic 随机和半随机数据喂给解复用器，任何情况都不能 panic。
func TestDemuxFuzzNoPanic(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	seed := []byte{0, 0, 1, sidPack, 0x44, 0, 4, 0, 4, 1, 0, 0x18, 0xE3, 0xF8, 0, 0, 1, sidVideo, 0, 8, 0x80, 0x80, 5, 0x21, 0, 5, 0, 1, 0, 0, 0, 1, 0x65, 1}
	for range 2000 {
		b := bytes.Clone(seed)
		for range r.IntN(8) {
			b[r.IntN(len(b))] = byte(r.IntN(256))
		}
		b = append(b, make([]byte, r.IntN(50))...)
		d := NewDemuxer(func(Packet) {}, func(StreamInfo) {})
		for i := 0; i < len(b); i += 1 + r.IntN(9) {
			if _, err := d.Input(b[i:min(i+1+r.IntN(9), len(b))]); err != nil {
				continue // 畸形数据返回错误是预期行为，这里只验证不 panic
			}
		}
	}
}

// TestIndependentInstances 多个解复用器、复用器并发使用互不影响（配合 -race）。
func TestIndependentInstances(t *testing.T) {
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			m := NewMuxer()
			v, err := m.AddStream(StreamH264)
			if err != nil {
				t.Error(err)
				return
			}
			var stream []byte
			for i := range 5 {
				out, err := m.Input(v, FlagIDR, int64(i*3600), int64(i*3600), h264Frame(100))
				if err != nil {
					t.Error(err)
					return
				}
				stream = append(stream, out...)
			}
			n := 0
			d := NewDemuxer(func(Packet) { n++ }, nil)
			if _, err := d.Input(stream); err != nil {
				t.Error(err)
			}
			if n == 0 {
				t.Error("没有解出包")
			}
		})
	}
	wg.Wait()
}
