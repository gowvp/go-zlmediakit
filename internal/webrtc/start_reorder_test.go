package webrtc

import (
	"errors"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// testRTP 构造只有 RTP 头的最小报文，序号写在第 2、3 字节。
func testRTP(seq uint16) []byte {
	return []byte{0x80, 96, byte(seq >> 8), byte(seq), 0, 0, 0, 0, 0, 0, 0, 1}
}

// collector 记录放出的序号，并让测试用通道等待放出完成，不用固定睡眠。
type collector struct {
	mu   sync.Mutex
	seqs []uint16
	ch   chan struct{}
}

// newCollector 创建收集器，ch 每放出一个包就通知一次。
func newCollector() *collector { return &collector{ch: make(chan struct{}, 1024)} }

// send 记录一个放出的包。
func (c *collector) send(raw []byte) error {
	seq := rtpSeq(raw)
	c.mu.Lock()
	c.seqs = append(c.seqs, seq)
	c.mu.Unlock()
	c.ch <- struct{}{}
	return nil
}

// wait 等到至少放出 n 个包，超时视为失败。
func (c *collector) wait(t *testing.T, n int) []uint16 {
	t.Helper()
	for range n {
		select {
		case <-c.ch:
		case <-time.After(5 * time.Second):
			t.Fatal("等待放出超时")
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]uint16(nil), c.seqs...)
}

// TestStartReorderSortsFirstBurst 窗口内乱序到达的首批包按序号放出，之后的包直接透传。
func TestStartReorderSortsFirstBurst(t *testing.T) {
	c := newCollector()
	r := newStartReorder(c.send, func(err error) { t.Error(err) }, nil)
	defer r.Close()
	for _, seq := range []uint16{2, 3, 1, 5, 4} {
		if err := r.Input(testRTP(seq)); err != nil {
			t.Fatal(err)
		}
	}
	got := c.wait(t, 5)
	if want := []uint16{1, 2, 3, 4, 5}; !equalSeqs(got, want) {
		t.Fatalf("放出顺序 = %v，期望 %v", got, want)
	}
	if err := r.Input(testRTP(7)); err != nil {
		t.Fatal(err)
	}
	if got := c.wait(t, 1); got[len(got)-1] != 7 {
		t.Fatalf("窗口之后应直接透传，得到 %v", got)
	}
}

// TestStartReorderWraparound 首批包跨序号回环时按回环后的先后排序。
func TestStartReorderWraparound(t *testing.T) {
	c := newCollector()
	r := newStartReorder(c.send, func(err error) { t.Error(err) }, nil)
	defer r.Close()
	for _, seq := range []uint16{0, 0xFFFF, 1, 0xFFFE} {
		if err := r.Input(testRTP(seq)); err != nil {
			t.Fatal(err)
		}
	}
	got := c.wait(t, 4)
	if want := []uint16{0xFFFE, 0xFFFF, 0, 1}; !equalSeqs(got, want) {
		t.Fatalf("放出顺序 = %v，期望 %v", got, want)
	}
}

// TestStartReorderFlushAtLimit 攒满上限就立刻放出，不等窗口结束。
func TestStartReorderFlushAtLimit(t *testing.T) {
	c := newCollector()
	r := newStartReorder(c.send, func(err error) { t.Error(err) }, nil)
	defer r.Close()
	for i := range maxStartReorderPackets {
		if err := r.Input(testRTP(uint16(i))); err != nil {
			t.Fatal(err)
		}
	}
	c.mu.Lock()
	n := len(c.seqs)
	c.mu.Unlock()
	if n != maxStartReorderPackets {
		t.Fatalf("攒满后已放出 %d 个，期望 %d", n, maxStartReorderPackets)
	}
}

// TestStartReorderShortPacket 太短没有序号的报文不会 panic，原样放出交给下游校验。
func TestStartReorderShortPacket(t *testing.T) {
	c := newCollector()
	r := newStartReorder(c.send, func(err error) { t.Error(err) }, nil)
	defer r.Close()
	if err := r.Input([]byte{1}); err != nil {
		t.Fatal(err)
	}
	c.wait(t, 1)
}

// TestStartReorderTimerError 定时放出时下游报错，交给 fail 处理；放出后的报错由 Input 返回。
func TestStartReorderTimerError(t *testing.T) {
	boom := errors.New("无效报文")
	failed := make(chan error, 1)
	r := newStartReorder(func([]byte) error { return boom }, func(err error) { failed <- err }, nil)
	defer r.Close()
	if err := r.Input(testRTP(1)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-failed:
		if !errors.Is(err, boom) {
			t.Fatalf("fail 收到 %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("等待 fail 超时")
	}
	if err := r.Input(testRTP(2)); !errors.Is(err, boom) {
		t.Fatalf("透传阶段的错误 = %v", err)
	}
}

// TestStartReorderClose 关闭后丢弃已攒的包并转为透传状态，后续窗口定时器即使触发也不会再放出。
func TestStartReorderClose(t *testing.T) {
	c := newCollector()
	r := newStartReorder(c.send, func(error) {}, nil)
	if err := r.Input(testRTP(1)); err != nil {
		t.Fatal(err)
	}
	r.Close()
	r.onTimer() // 模拟关闭瞬间定时器已经触发的情况
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.seqs) != 0 {
		t.Fatalf("关闭后仍放出 %v", c.seqs)
	}
}

// equalSeqs 比较两个序号列表是否相同。
func equalSeqs(a, b []uint16) bool { return slices.Equal(a, b) }

// manualPushInput 创建推流入口并把整理窗口拉长到 1 小时：测试用 onTimer 手动放出首批包，
// 不依赖真实时钟，也就不会因为机器忙而在窗口中途被定时器放出。
func manualPushInput(t *testing.T, input *rtp.Track, id media.CodecID) *startReorder {
	t.Helper()
	entry := pushInput(input, id, 90000, func(err error) { t.Errorf("定时放出失败: %v", err) })
	entry.window = time.Hour
	t.Cleanup(entry.Close)
	return entry
}

// startUnits 读入测试用 H264 样片，返回按 NAL 拆开的单元：0 是 SPS，1 是 PPS，2 是 IDR，3 起是预测帧。
func startUnits(t *testing.T) [][]byte {
	t.Helper()
	raw, err := os.ReadFile("../../testdata/media/h264_320x240_15.h264")
	if err != nil {
		t.Fatal(err)
	}
	var units h264.AnnexB
	if err := units.Unmarshal(raw); err != nil {
		t.Fatal(err)
	}
	return units
}

// TestPushInputReordersFirstBurst 首批包 IDR、PPS、SPS 反序到达（序号 3、2、1、4）时，
// 入口先按序号整理再交给排序器：排序器输出 1、2、3、4，SPS 没被当成迟到包丢掉，首个 IDR 让轨道就绪。
// 这是确定性用例：窗口拉长后手动放出，覆盖「接入整理器」这一步；入口不整理时序号 1、2 会被丢掉。
func TestPushInputReordersFirstBurst(t *testing.T) {
	units := startUnits(t)
	for _, order := range [][]uint16{{3, 2, 1, 4}, {4, 2, 1, 3}, {2, 4, 3, 1}} {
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
		if len(seen) != 0 {
			t.Fatalf("输入 %v：窗口内不应放出，实际 %v", order, seen)
		}
		entry.onTimer()
		if info := track.Info(); !slices.Equal(seen, []uint16{1, 2, 3, 4}) || !started || !info.Ready || info.KeyFrames != 1 {
			t.Errorf("输入 %v，排序后 %v，ready=%t，关键帧 %d", order, seen, info.Ready, info.KeyFrames)
		}
	}
}

// TestPushInputCopiesBufferedPackets 读取协程每次都复用同一块缓冲区读包：包进了整理窗口后，
// 调用方立刻改写缓冲区，放出的包内容也必须保持原样，否则整理器没有复制报文。
func TestPushInputCopiesBufferedPackets(t *testing.T) {
	input := rtp.NewTrack(rtp.DefaultMaxSizeKB, nil)
	var seen []uint16
	var payloads [][]byte
	input.OnSorted = func(pkt *rtp.Packet) {
		seen = append(seen, pkt.Seq())
		payloads = append(payloads, slices.Clone(pkt.Payload()))
	}
	entry := manualPushInput(t, input, media.CodecH264)
	buf := make([]byte, 1500)
	want := [][]byte{{0x41, 1, 1}, {0x41, 2, 2}, {0x41, 3, 3}}
	for i, payload := range want {
		wire := layerPacket(t, uint16(i+1), payload)
		n := copy(buf, wire)
		if err := entry.Input(buf[:n]); err != nil {
			t.Fatal(err)
		}
		for j := range buf {
			buf[j] = 0xff
		}
	}
	entry.onTimer()
	if !slices.Equal(seen, []uint16{1, 2, 3}) {
		t.Fatalf("放出序号 %v", seen)
	}
	for i := range want {
		if !slices.Equal(payloads[i], want[i]) {
			t.Fatalf("第 %d 个包内容 %x，期望 %x", i+1, payloads[i], want[i])
		}
	}
}

// TestPushInputFailCancels 窗口到期放出时报文无效，入口调用 fail 通知会话取消。
func TestPushInputFailCancels(t *testing.T) {
	input := rtp.NewTrack(rtp.DefaultMaxSizeKB, nil)
	failed := make(chan error, 1)
	entry := pushInput(input, media.CodecH264, 90000, func(err error) { failed <- err })
	defer entry.Close()
	entry.window = time.Millisecond
	if err := entry.Input([]byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-failed:
		if err == nil {
			t.Fatal("fail 收到空错误")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("等待 fail 超时")
	}
}
