package rtspserver

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// heldPublication 使用真实注册表和包环，长窗口只由测试主动结束，避免依赖机器速度。
func heldPublication(t *testing.T) *session {
	t.Helper()
	srv := NewServer(ServerConfig{Media: media.NewRegistry(nil)})
	s := newSession(srv, nil)
	s.info.App, s.info.Stream = "live", "camera"
	s.option.ContinuePushMS = uint32(time.Minute / time.Millisecond)
	s.disconnected, s.recording = true, true
	s.stream = &live{}
	if err := s.publish(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Error(err)
		}
	})
	s.stream.pub.release(s)
	return s
}

// TestPublicationClosing 主动关流已经置位但收尾尚未执行时，另一个端口也不能接管。
func TestPublicationClosing(t *testing.T) {
	s := heldPublication(t)
	p := s.stream.pub
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	if p.resume(newSession(s.srv, nil), s.source, s.stream) {
		t.Fatal("正在关闭的流被接管")
	}
	if !s.source.Close(true) || s.srv.cfg.Media.Find(media.SchemaRTSP, "", "live", "camera") != nil {
		t.Fatal("等待续推时关流没有立即注销")
	}
}

// TestPublicationClaim 两个发布者同时重连，只能有一个拿到写入权，过期回调不得误关后来者。
func TestPublicationClaim(t *testing.T) {
	s := heldPublication(t)
	p := s.stream.pub
	var group sync.WaitGroup
	results := make(chan bool, 2)
	for range 2 {
		group.Go(func() {
			results <- p.resume(newSession(s.srv, nil), s.source, s.stream)
		})
	}
	group.Wait()
	if <-results == <-results {
		t.Fatal("同名续推没有互斥")
	}
	next := p.current.Load()
	next.recording, next.disconnected = true, true
	next.option = s.option
	p.release(next)
	p.expire(s)
	if !p.waiting() {
		t.Fatal("旧计时器关闭了新会话")
	}
	if err := s.srv.Close(); err != nil {
		t.Fatal(err)
	}
	if p.waiting() || s.srv.cfg.Media.Find(media.SchemaRTSP, "", "live", "camera") != nil {
		t.Fatal("关服残留待续推源")
	}
}

// TestPublicationSlowReader 模拟队列已满的读者，确认不会阻塞快读者或在回收后留下订阅。
func TestPublicationSlowReader(t *testing.T) {
	s := heldPublication(t)
	q := s.stream.packets
	slow := q.Subscribe(ring.SubOptions{QueueSize: 1})
	fast := q.Subscribe(ring.SubOptions{QueueSize: 2})
	for range 2 {
		q.Write(&rtp.Packet{}, true)
	}
	if !errors.Is(slow.Err(), ring.ErrSlowSubscriber) || fast.Err() != nil || len(fast.C()) != 2 {
		t.Fatal("慢端影响其他读者")
	}
	if !s.source.Close(true) || !errors.Is(fast.Err(), ring.ErrRingClosed) {
		t.Fatal("关流仍有订阅")
	}
}
