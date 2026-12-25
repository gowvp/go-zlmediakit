package ring

import (
	"errors"
	"sync"
	"testing"
)

// TestDemandSubscription 让三路共用两组 GOP，分别检查按需回放、清空和录像回溯。
func TestDemandSubscription(t *testing.T) {
	r := New[string](64, 2, nil)
	defer r.Close()
	r.Write("无人时的关键帧", true)
	first := r.Subscribe(SubOptions{DemandGroup: "rtsp"})
	r.Write("中间帧", false)
	second := r.Subscribe(SubOptions{DemandGroup: "rtsp"})
	if first.ReplayLen() != 0 || second.ReplayLen() != 0 {
		t.Fatal("首个新关键帧前不应回放")
	}
	r.Write("有人时的关键帧", true)
	first.Close()
	late := r.Subscribe(SubOptions{DemandGroup: "rtsp"})
	if late.ReplayLen() != 1 || recv(t, late).Data != "有人时的关键帧" {
		t.Fatal("连续观看期间应回放最新 GOP")
	}
	ts := r.Subscribe(SubOptions{DemandGroup: "ts"})
	if ts.ReplayLen() != 0 {
		t.Fatal("TS 读到了 RTSP 的旧 GOP")
	}
	late.Close()
	second.Close()
	again := r.Subscribe(SubOptions{DemandGroup: "rtsp"})
	if again.ReplayLen() != 0 {
		t.Fatal("无人后重新加入时回放了旧 GOP")
	}
	record := r.Subscribe(SubOptions{})
	if record.ReplayLen() != 3 || recv(t, record).Data != "无人时的关键帧" {
		t.Fatal("录制回溯丢帧")
	}
	r.Write("新帧", true)
	if recv(t, ts).Data != "新帧" || recv(t, again).Data != "新帧" {
		t.Fatal("协议间互相干扰")
	}
}

// TestDemandSlowReader 验证慢连接被动摘除也会结束这一轮回放，重复关闭不能影响新连接。
func TestDemandSlowReader(t *testing.T) {
	r := New[string](64, 1, nil)
	defer r.Close()
	opts := SubOptions{DemandGroup: "fmp4", QueueSize: 1}
	slow := r.Subscribe(opts)
	r.Write("首帧", true)
	r.Write("溢出", false)
	if !errors.Is(slow.Err(), ErrSlowSubscriber) {
		t.Fatal(slow.Err())
	}
	next := r.Subscribe(opts)
	slow.Close()
	if next.ReplayLen() != 0 || r.Readers() != 1 {
		t.Fatal("慢端退出后残留了回放或读者")
	}
}

// TestDemandConcurrentClose 重复交错末位退出和新接入，两个合法顺序都不能跨过下次无人边界。
func TestDemandConcurrentClose(t *testing.T) {
	r := New[string](64, 1, nil)
	defer r.Close()
	opts := SubOptions{DemandGroup: "ts", QueueSize: 4}
	for range 50 {
		old := r.Subscribe(opts)
		if old.ReplayLen() != 0 {
			t.Fatal("上轮回放泄漏")
		}
		r.Write("旧帧", true)
		var wg sync.WaitGroup
		wg.Go(old.Close)
		current := r.Subscribe(opts)
		wg.Wait()
		r.Write("新帧", true)
		if current.ReplayLen() > 0 && recv(t, current).Data != "旧帧" {
			t.Fatal("旧 GOP 错位")
		}
		if recv(t, current).Data != "新帧" {
			t.Fatal("新接入丢帧")
		}
		current.Close()
		if r.Readers() != 0 {
			t.Fatal("读者未回收")
		}
	}
}

// TestValidatedDemandColdReplay 验证授权只影响本次冷历史，不能绕过显式NoCache或慢读者限制。
func TestValidatedDemandColdReplay(t *testing.T) {
	r := New[string](64, 1, nil)
	defer r.Close()
	r.Write("existing-key", true)
	s := r.Subscribe(SubOptions{DemandGroup: "rtsp", AllowColdReplay: true, QueueSize: 1})
	if s.ReplayLen() != 1 || recv(t, s).Data != "existing-key" {
		t.Fatal("已验证历史未原子重放")
	}
	r.Write("live", false)
	if recv(t, s).Data != "live" {
		t.Fatal("历史和实时边界丢帧")
	}
	// 先有历史的队列容量为2，故第三条未消费写入触发原慢读者门槛。
	for _, f := range []string{"1", "2", "3"} {
		r.Write(f, false)
	}
	if !errors.Is(s.Err(), ErrSlowSubscriber) {
		t.Fatal("冷历史绕过慢读者限制", s.Err())
	}
	s.Close()
	a := r.Subscribe(SubOptions{DemandGroup: "rtsp"})
	defer a.Close()
	if a.ReplayLen() != 0 {
		t.Fatal("未验证重连错误继承冷授权")
	}
	b := r.Subscribe(SubOptions{DemandGroup: "rtsp", NoCache: true, AllowColdReplay: true})
	defer b.Close()
	if b.ReplayLen() != 0 {
		t.Fatal("显式NoCache被绕过")
	}
}
