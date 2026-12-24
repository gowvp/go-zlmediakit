package rtpsender

import (
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
)

// TestOriginLimitWake 让真实订阅队列积压，依次验证排空、发送器停止、关源能够唤醒正在等待的接收方。
func TestOriginLimitWake(t *testing.T) {
	for _, mode := range []string{"drain", "stop", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			r := ring.New[media.FrameRef](32, 1, nil)
			defer r.Close()
			c := new(MuxController)
			s := NewSender(Args{SSRC: "1", ConType: ConTCPActive, EnableOriginRecvLimit: true}, "")
			e := &entry{sender: s, sub: r.Subscribe(ring.SubOptions{}), limited: true}
			if !c.register(t.Context(), e) {
				t.Fatal("未登记发送者")
			}
			defer c.Close()
			for range maxPendingFrames {
				r.Write(media.FrameRef{}, false)
			}
			cancel := make(chan struct{})
			done := make(chan bool, 1)
			go func() { done <- c.WaitWritable(cancel) }()
			waitOriginPaused(t, c, e, done)
			switch mode {
			case "drain":
				go e.pump(c)
			case "stop":
				c.StopSendRtp("")
			case "cancel":
				close(cancel)
			}
			select {
			case ok := <-done:
				if ok != (mode != "cancel") {
					t.Fatalf("恢复状态错误 %v", ok)
				}
			case <-time.After(controllerTimeout):
				t.Fatal("收流未从暂停状态退出")
			}
		})
	}
}

// waitOriginPaused 只在观察到目标等待信号后才执行关闭动作，避免没有真正阻塞的测试误过。
func waitOriginPaused(t *testing.T, c *MuxController, e *entry, done <-chan bool) {
	t.Helper()
	until := time.After(controllerTimeout)
	for {
		c.mu.Lock()
		waiting := e.ready != nil
		c.mu.Unlock()
		if waiting {
			return
		}
		select {
		case <-done:
			t.Fatal("发生积压却未暂停")
		case <-until:
			t.Fatal("未进入等待状态")
		case <-time.After(time.Millisecond):
		}
	}
}
