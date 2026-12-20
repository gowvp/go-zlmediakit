package rtpserver

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
)

// TestRTPSockFamily 按实际监听地址验证两种端口分配方式，不能把双栈通配地址一律改成 IPv4。
func TestRTPSockFamily(t *testing.T) {
	for _, listen := range []func(context.Context, string, uint16) (net.PacketConn, error){netx.ListenUDP, netx.ListenUDPPlain} {
		for _, host := range []string{"0.0.0.0", "::", "127.0.0.1"} {
			pc, err := listen(t.Context(), host, 0)
			if err != nil {
				t.Fatal(err)
			}
			got := sockInfoOf(pc.LocalAddr(), &net.UDPAddr{IP: net.ParseIP("::ffff:127.0.0.1")}, "live")
			if err := pc.Close(); err != nil {
				t.Fatal(err)
			}
			if got.LocalIP != host || got.PeerIP != "127.0.0.1" {
				t.Errorf("监听 %s 实际来源 %+v", host, got)
			}
		}
	}
	if got := sockInfoOf(nil, nil, "live"); got.LocalIP != "::" || got.PeerIP != "::" {
		t.Errorf("地址未知应保留双栈通配地址 %+v", got)
	}
}

// TestRTPRegistrationLoss 模拟三个期望包中少一个，检查官方按整数百分比报告并且不会重复消耗同一区间。
func TestRTPRegistrationLoss(t *testing.T) {
	p := newProcess(newTestEnv(t, nil, nil), testTuple, TrackAll)
	defer p.Close()
	p.mu.Lock()
	for _, seq := range []uint16{100, 102} {
		p.recv.OnRTP(seq, 0, 0, psSampleRate, rtpHeaderMin)
	}
	p.mu.Unlock()
	if got, empty := p.LossRate(), p.LossRate(); got != 33 || empty != -1 {
		t.Fatalf("有丢包及空区间应为 33 和 -1，得到 %v 和 %v", got, empty)
	}
}

// TestRTSPSourceTraffic 同一个 PS 样本分两次输入，额外两个读者不应改变分轨累计量，关流后重推独立计数。
func TestRTSPSourceTraffic(t *testing.T) {
	pkts := psPackets(t, 15, 30)
	env := newTestEnv(t, nil, nil)
	clock := &fakeClock{t: time.Now()}
	env.Clock = clock.now
	NewManager(env)
	var expected uint64
	for _, readers := range []int{0, 2} {
		p := newProcess(env, testTuple, TrackAll)
		defer p.Close()
		mid := len(pkts) / 2
		if err := feed(p, true, pkts[:mid]); err != nil {
			t.Fatal(err)
		}
		var src *media.Source
		eventually(t, "RTSP 登记", func() bool {
			src = env.Registry.Find(media.SchemaRTSP, testTuple.Vhost, testTuple.App, testTuple.Stream)
			return src != nil
		})
		for range readers {
			src.AddReader()
		}
		if err := feed(p, true, pkts[mid:]); err != nil {
			t.Fatal(err)
		}
		clock.advance(time.Second)
		total := src.TotalBytes(media.TrackInvalid)
		if total == 0 || src.TotalBytes(media.TrackVideo) == 0 || src.TotalBytes(media.TrackAudio) == 0 || src.BytesSpeed(media.TrackInvalid) != total {
			t.Fatalf("分轨累计或一秒速率错误 %d", total)
		}
		if readers > 0 && total != expected {
			t.Fatalf("两个读者时累计 %d，无读者时 %d", total, expected)
		}
		expected = total
		p.Close()
	}
}
