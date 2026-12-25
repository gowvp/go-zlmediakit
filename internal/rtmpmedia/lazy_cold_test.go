package rtmpmedia

import (
	"bytes"
	"testing"
	"time"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// TestLazyColdReplayConcurrent 验证两个首位会话原子共享一次真实 IDR 和 P 帧历史，实时衔接不重复。
// 允许超长：同一来源需要连续核对双订阅共享历史、实时接续以及父帧环没有收到重复历史。
func TestLazyColdReplayConcurrent(t *testing.T) {
	reg, m := newColdReplaySource(t)
	defer m.Close()
	feedColdFrame(t, m, 0, true)
	feedColdFrame(t, m, 40, false)
	feedColdFrame(t, m, 80, false)
	feedColdFrame(t, m, 1000, true)
	feedColdFrame(t, m, 1040, false)
	feedColdFrame(t, m, 1080, false)
	s := reg.lookup(streamKey(testInfo("cold-replay")))
	parent := m.Subscribe(ring.SubOptions{NoCache: true})
	defer parent.Close()
	ch := make(chan rtmp.SessionSubscription, 2)
	for range 2 {
		go func() {
			snap, ok := s.PrepareSessionPlayback()
			if !ok || len(snap.Config) == 0 {
				t.Error("没有原子历史及编码头")
			}
			ch <- snap.Sub
		}()
	}
	a, b := waitLazySnapshot(t, ch), waitLazySnapshot(t, ch)
	defer a.Close()
	defer b.Close()
	if a.ReplayLen() < 2 || b.ReplayLen() != a.ReplayLen() {
		t.Fatal("冷历史缺失")
	}
	p := readLazyMedia(t, a)
	if q := readLazyMedia(t, b); p != q || !p.IsVideoKeyFrame() || !bytes.Contains(p.PayloadBytes(), w.H264Key()[9:]) || p.Timestamp != 1000 {
		t.Fatal("真实IDR错误或重复封包")
	}
	p = readLazyMedia(t, a)
	if q := readLazyMedia(t, b); p != q || p.Timestamp != 1040 {
		t.Fatal("后续历史帧不一致")
	}
	feedColdFrame(t, m, 1120, false)
	for _, sub := range []rtmp.SessionSubscription{a, b} {
		if got := readLazyMedia(t, sub); got.Timestamp != 1080 {
			t.Fatal("实时衔接失败")
		}
	}
	// 父帧环只收到真正输入的新帧，不能收到历史重放的1000/1040。
	select {
	case it := <-parent.C():
		if it.Data.Value().DTS < 1120 {
			t.Fatal("重放泄漏到父帧环")
		}
	default:
		t.Fatal("父帧环未收到真实输入")
	}
}

// waitLazySnapshot 限制冷订阅准备等待，避免回归导致用例长期挂起。
func waitLazySnapshot(t *testing.T, ch <-chan rtmp.SessionSubscription) rtmp.SessionSubscription {
	t.Helper()
	select {
	case sub := <-ch:
		if sub == nil {
			t.Fatal("没有准备主动订阅")
		}
		return sub
	case <-time.After(5 * time.Second):
		t.Fatal("主动订阅准备超时")
	}
	return nil
}

// readLazyMedia 从主动读者读取一条真实媒体包。
func readLazyMedia(t *testing.T, s rtmp.SessionSubscription) *rtmp.Packet {
	t.Helper()
	select {
	case <-s.Ready():
		it, ok, closed := s.Pull()
		if !ok || closed {
			t.Fatalf("主动媒体已关闭 %v", s.Err())
		}
		return it.Data
	case <-time.After(time.Second):
		t.Fatal("主动媒体超时")
	}
	return nil
}
