package rtspserver

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// TestIDRBurstQueueCompatibility 真实H264 FU-A拆分一个1024包的IDR，比较硬套512、旧4096及现有网络队列。
// 即使健康观察者尚未获调度，协议的显式合法批次容量也能保存整个关键帧。
// 允许超长：健康和慢端在同一源关键帧突发下时序对照。
func TestIDRBurstQueueCompatibility(t *testing.T) {
	const mtu = 1200
	maker, err := rtp.NewMaker(rtp.MakerConfig{MTU: mtu, SampleRate: 90000, PayloadType: 96})
	if err != nil {
		t.Fatal(err)
	}
	enc := rtp.NewH264Encoder(maker, rtp.VideoOptions{LowLatency: true})
	nal := make([]byte, 1+maxCachedPackets*(mtu-12-2))
	nal[0] = 0x65
	for i := 1; i < len(nal); i++ {
		nal[i] = 0x80
	}
	pkts := enc.Input(media.Frame{Codec: media.CodecH264, DTS: 100, Data: nal})
	if len(pkts) != maxCachedPackets || !pkts[0].KeyStart || !pkts[len(pkts)-1].Mark() {
		t.Fatalf("IDR夹具不正确，包数%d", len(pkts))
	}
	l := &live{packets: ring.New[*rtp.Packet](1024, 1, nil)}
	defer l.packets.Close()
	_, healthy := l.SubscribePackets()
	defer healthy.Close()
	small := l.packets.Subscribe(ring.SubOptions{NoCache: true, QueueSize: 512})
	defer small.Close()
	legacy := l.packets.Subscribe(ring.SubOptions{NoCache: true, QueueSize: 4096})
	defer legacy.Close()
	l.packets.WriteBatch(pkts, true)
	if small.Err() != ring.ErrSlowSubscriber || healthy.Err() != nil || legacy.Err() != nil {
		t.Fatal("合法IDR批容量保护失效")
	}
	for _, sub := range []*ring.Subscriber[*rtp.Packet]{healthy, legacy} {
		for i, p := range pkts {
			v, ok := <-sub.C()
			if !ok || v.Data != p || v.Key != (i == 0) || v.More != (i+1 < len(pkts)) {
				t.Fatalf("正常读者IDR媒体缺口或边界错误%d", i)
			}
		}
	}
	for i := range 512 {
		v, ok := <-small.C()
		if !ok || v.Data != pkts[i] || !v.More {
			t.Fatalf("硬512断开前顺序错误%d", i)
		}
	}
	if _, ok := <-small.C(); ok {
		t.Fatal("硬512误丢IDR后仍维持连接")
	}
}
