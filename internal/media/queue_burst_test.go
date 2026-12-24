package media

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/ring"
)

// TestFrameQueueBurstCompatibility 模拟同源关键帧后连续到达的媒体帧。
// 健康读者每帧读取，两个慢读者故意不读，分别用新旧队列上限。
// 健康者不会漏帧；512慢端超限后明确断开，而不是继续悄悄丢帧。
func TestFrameQueueBurstCompatibility(t *testing.T) {
	r := ring.New[FrameRef](1024, 1, nil)
	defer r.Close()
	healthy := r.Subscribe(ring.SubOptions{NoCache: true})
	defer healthy.Close()
	small := r.Subscribe(ring.SubOptions{NoCache: true})
	defer small.Close()
	legacy := r.Subscribe(ring.SubOptions{NoCache: true, QueueSize: 4096})
	defer legacy.Close()
	for i := range 700 {
		nal := byte(0x41)
		if i == 0 {
			nal = 0x65
		}
		f := Frame{Codec: CodecH264, DTS: uint64(i), Data: []byte{nal, 0x80}}
		r.Write(FrameRef{frame: &f}, i == 0)
		v, ok := <-healthy.C()
		if !ok || v.Data.Value().DTS != uint64(i) || v.Key != (i == 0) {
			t.Fatalf("健康读者媒体缺口 %d", i)
		}
	}
	if small.Err() != ring.ErrSlowSubscriber || legacy.Err() != nil || healthy.Err() != nil {
		t.Fatal("阻塞512读者未单独断开，或误伤正常/旧容量读者")
	}
	for i := range 512 {
		v, ok := <-small.C()
		if !ok || v.Data.Value().DTS != uint64(i) {
			t.Fatalf("小队列断开前非连续 %d", i)
		}
	}
	if _, ok := <-small.C(); ok {
		t.Fatal("小队列被踢后仍在继续接收")
	}
	for i := range 700 {
		v, ok := <-legacy.C()
		if !ok || v.Data.Value().DTS != uint64(i) {
			t.Fatalf("旧大队列阻塞突发时媒体缺口 %d", i)
		}
	}
}
