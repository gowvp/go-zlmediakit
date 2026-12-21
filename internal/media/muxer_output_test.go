package media

import (
	"testing"
	"time"
)

// TestDemandAdmit 按需开启时，最后一个观众离开后的下一帧先清一次缓存，之后不再重复清；
// 没有人看时这一帧不处理，有人看就处理；没开按需则永不清缓存并始终处理。
func TestDemandAdmit(t *testing.T) {
	d := NewDemand(true)
	cleared := 0
	clear := func() { cleared++ }
	if !d.Admit(clear) || cleared != 0 {
		t.Fatal("刚创建时应处理帧且不清缓存")
	}
	d.OnReaderChanged(0)
	if d.Admit(clear) || cleared != 1 {
		t.Fatalf("没人看时不处理该帧，并清一次缓存，cleared=%d", cleared)
	}
	if d.Admit(clear) || cleared != 1 {
		t.Fatalf("缓存只清一次，cleared=%d", cleared)
	}
	d.OnReaderChanged(1)
	if !d.Admit(clear) || cleared != 1 {
		t.Fatal("有人看后应处理帧且不再清缓存")
	}
	if !d.Admit(nil) {
		t.Fatal("回调为空也应正常返回")
	}
	d.OnReaderChanged(0)
	if d.Admit(nil) || d.Admit(clear) || cleared != 1 {
		t.Fatal("清缓存标记被空回调消耗后不应再清")
	}

	off := NewDemand(false)
	off.OnReaderChanged(0)
	if !off.Admit(clear) || cleared != 1 {
		t.Fatal("没开按需时应始终处理帧且不清缓存")
	}
}

// TestDemandAdmit_callbackMayNotifyReaders 清缓存回调里再通知观众人数变化不能死锁，
// 因为输出清缓存时可能触发订阅人数回调，而它要拿同一把锁。
func TestDemandAdmit_callbackMayNotifyReaders(t *testing.T) {
	d := NewDemand(true)
	d.OnReaderChanged(0)
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.Admit(func() { d.OnReaderChanged(1) })
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("清缓存回调没有结束")
	}
	if !d.Enabled() {
		t.Fatal("回调里通知有人观看后应处于启用状态")
	}
}
