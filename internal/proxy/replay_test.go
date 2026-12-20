package proxy

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// replayTestOutput 通过事件通知测试何时进入重试，避免固定等待造成误判。
type replayTestOutput struct {
	testOutput
	detached chan struct{}
}

// Detach 模拟保留输出并断开输入，重复调用会暴露旧连接的重复释放。
func (o *replayTestOutput) Detach() bool {
	close(o.detached)
	return true
}

// TestManagerReplay 在等待重试时并发删除，要求输出只被关闭一次且代理表里不留任务。
func TestManagerReplay(t *testing.T) {
	opt := testOptions()
	opt.RetryCount = -1
	out := &replayTestOutput{detached: make(chan struct{})}
	out.src = media.NewSource(media.SchemaRTMP, opt.MediaTuple, true, nil)
	m := NewManager(func(Options, func()) (Puller, Output, error) {
		return playFunc(func(ctx context.Context, s MediaSink) error {
			if err := s.WritePacket(9, 0, nil); err != nil {
				return err
			}
			if err := s.Close(); err != nil {
				return err
			}
			return io.EOF
		}), out, nil
	})
	defer m.Close()
	key, err := m.AddStreamProxy(opt, false)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-out.detached:
	case <-time.After(time.Second):
		t.Fatalf("没有保留输出，关闭次数 %d", out.closed.Load())
	}
	if out.closed.Load() != 0 {
		t.Fatal("等待重试时提前注销")
	}
	deleted := make(chan bool, 2)
	for range 2 {
		go func() { deleted <- m.DelStreamProxy(key) }()
	}
	if <-deleted == <-deleted || out.closed.Load() != 1 {
		t.Fatal("并发删除未正确释放输出")
	}
	if _, ok := m.GetProxyInfo(key); ok {
		t.Fatal("删除后仍有重试任务")
	}
}

// TestManagerReplayStatus 首次握手失败不能算成功，曾播出后再次握手失败仍按现有观众统计，不恢复旧轨道。
func TestManagerReplayStatus(t *testing.T) {
	p := &stream{opt: testOptions()}
	p.disconnected(false, io.EOF)
	if info := p.info(); info["status"] != 1 || info["rePullCount"] != 0 {
		t.Fatal(info)
	}
	src := media.NewSource(media.SchemaRTMP, p.opt.MediaTuple, true, nil)
	src.AddReader()
	p.src, p.since, p.replay = src, time.Now(), &testOutput{src: src}
	p.disconnected(true, io.EOF)
	p.disconnected(false, io.EOF)
	info := p.info()
	if info["status"] != 0 || info["totalReaderCount"] != 1 || info["rePullCount"] != 1 || len(info["tracks"].([]any)) != 0 {
		t.Fatal(info)
	}
	src.RemoveReader()
	if info := p.info(); info["totalReaderCount"] != 0 {
		t.Fatal(info)
	}
	p.replay = nil
	p.disconnected(false, io.EOF)
	if p.held != nil {
		t.Fatal("输出释放后仍然持有旧媒体源")
	}
}
