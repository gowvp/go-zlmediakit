package rtpserver

import (
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// pausedSender 让真实 TCP 收流停在发送队列等待点，用于检查关源通知与连接回收的先后顺序。
type pausedSender struct{ waiting chan struct{} }

// WaitWritable 只等待关源通知。若先等收包协程退出，这个测试会因相互等待而失败。
func (p pausedSender) WaitWritable(cancel <-chan struct{}) bool {
	close(p.waiting)
	<-cancel
	return false
}

// Close 不需要回收实体发送器，等待者由收流处理对象的停止信号唤醒。
func (pausedSender) Close() {}

// TestClosePausedOrigin 把 TCP 服务关停和并发重复关闭放在同一场景，确认收到取消后能立刻复用监听端口。
// 允许超长：需要真实注册流、等待暂停、并发关闭和复用端口来验证关闭次序。
func TestClosePausedOrigin(t *testing.T) {
	m, env := newManager(t, &fakeHooks{}, nil)
	port := open(t, m, Params{TCPMode: TCPModePassive})
	conn, err := net.Dial("tcp", net.JoinHostPort(loopback, fmt.Sprint(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	data := tcpStream(psPackets(t, 5, 30))
	if _, err := conn.Write(data); err != nil {
		t.Fatal(err)
	}
	eventually(t, "流登记", func() bool { return streamsOf(env, "live") == 5 })
	proc := m.find(testTuple).Process()
	proc.mu.Lock()
	mux := proc.muxer
	proc.mu.Unlock()
	pause := pausedSender{waiting: make(chan struct{})}
	mux.SenderController(func() media.SenderController { return pause })
	if _, err := conn.Write(data); err != nil {
		t.Fatal(err)
	}
	select {
	case <-pause.waiting:
	case <-time.After(3 * time.Second):
		t.Fatal("源未暂停")
	}
	done := make(chan bool, 2)
	for range 2 {
		go func() { done <- m.Close(testTuple) }()
	}
	hits := 0
	for range 2 {
		select {
		case hit := <-done:
			if hit {
				hits++
			}
		case <-time.After(3 * time.Second):
			proc.cancelInput()
			t.Fatal("关闭没有解除收流等待")
		}
	}
	if hits != 1 {
		t.Fatalf("关闭命中 %d 次", hits)
	}
	open(t, m, Params{Port: port, TCPMode: TCPModePassive})
}
