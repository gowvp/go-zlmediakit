package hook

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

// orderDeadline 是等通知到齐的时限，正常情况远远用不到。
const orderDeadline = 5 * time.Second

// changedClient 创建只开 on_stream_changed 的客户端，不重试，地址由用例指定。
func changedClient(t *testing.T, url string) *Client {
	t.Helper()
	return New(newConfig(t, map[string]string{
		"hook.enable": "1", "hook.retry": "0", "hook.timeoutSec": "10",
		"hook.on_stream_changed": url, config.KeyMediaServerID: "order",
	}), nil)
}

// checkSameStreamOrder 让同一条流反复注册、注销，核对接收端收到的先后和事件先后一致。
func checkSameStreamOrder(t *testing.T, r *receiver, rounds int) {
	t.Helper()
	reg := media.NewRegistry(nil)
	defer changedClient(t, r.srv.URL).BindMedia(t.Context(), reg)()
	for range rounds {
		registerStream(t, reg, media.SchemaRTMP, "same").Unregister()
	}
	deadline := time.After(orderDeadline)
	for r.count() < 2*rounds {
		select {
		case <-deadline:
			t.Fatalf("只收到 %d 条通知，期望 %d", r.count(), 2*rounds)
		case <-time.After(time.Millisecond): // 轮询间隔：慢接收端不应答，收不到 arrived 信号
		}
	}
	for i := range 2 * rounds {
		if got := r.at(i).body["regist"]; got != (i%2 == 0) {
			t.Fatalf("第 %d 条通知 regist=%v，和事件先后不一致", i, got)
		}
	}
}

// TestStreamChangedSameStreamInOrder 接收端立即应答时，同一条流的通知严格按事件先后到达。
func TestStreamChangedSameStreamInOrder(t *testing.T) {
	checkSameStreamOrder(t, newReceiver(t), 40)
}

// TestStreamChangedSlowReceiverInOrder 接收端一直不应答时，同一条流的通知仍按先后全部到达，
// 说明保持先后不依赖应答，慢接收端也不会让后面的通知排队。
func TestStreamChangedSlowReceiverInOrder(t *testing.T) {
	const rounds = 10
	release := make(chan struct{})
	replies := make([]func(http.ResponseWriter), 2*rounds)
	for i := range replies {
		replies[i] = func(w http.ResponseWriter) { <-release; okReply(w) }
	}
	r := newReceiver(t, replies...)
	defer close(release)
	checkSameStreamOrder(t, r, rounds)
}

// TestStreamOrderIndependentStreams 一条流的通知卡在连接阶段时，别的流不受影响。
func TestStreamOrderIndependentStreams(t *testing.T) {
	o := newStreamOrder(time.Hour)
	blocked := o.enter(streamKey{stream: "a"})
	defer blocked.release()
	other := o.enter(streamKey{stream: "b"})
	defer other.release()
	done := make(chan struct{})
	go func() { other.wait(t.Context()); close(done) }()
	select {
	case <-done:
	case <-time.After(orderDeadline):
		t.Fatal("不同的流不该互相等待")
	}
}

// TestStreamOrderLimitAndCleanup 前一条一直发不出去时最多等到时限；全部放行后不留下登记。
func TestStreamOrderLimitAndCleanup(t *testing.T) {
	o := newStreamOrder(20 * time.Millisecond)
	first, second := o.enter(streamKey{stream: "a"}), o.enter(streamKey{stream: "a"})
	done := make(chan struct{})
	go func() { second.wait(t.Context()); close(done) }()
	select {
	case <-done:
	case <-time.After(orderDeadline):
		t.Fatal("超过时限仍在等前一条")
	}
	second.release()
	first.release()
	first.release() // 重复放行不能出错
	if n := len(o.last); n != 0 {
		t.Fatalf("全部放行后还剩 %d 条登记", n)
	}
}

// TestStreamOrderContextDone 服务退出时等待立即结束。
func TestStreamOrderContextDone(t *testing.T) {
	o := newStreamOrder(time.Hour)
	first, second := o.enter(streamKey{stream: "a"}), o.enter(streamKey{stream: "a"})
	defer first.release()
	defer second.release()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan struct{})
	go func() { second.wait(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(orderDeadline):
		t.Fatal("ctx 结束后仍在等待")
	}
}

// TestStreamChangedReleasedOnFailure 接收端拒绝连接时，第一次尝试失败就放行后一条，不等重试间隔。
func TestStreamChangedReleasedOnFailure(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	url := fmt.Sprintf("http://%s/", l.Addr())
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	c := New(newConfig(t, map[string]string{"hook.enable": "1", "hook.retry": "3", "hook.retry_delay": "3600", "hook.timeoutSec": "1"}), nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sent := make(chan struct{})
	go func() {
		// 重试间隔是一小时，这个调用要到 ctx 取消才返回；返回的错误与本用例无关，只看放行时机。
		if _, err := c.Post(onFirstSent(ctx, sync.OnceFunc(func() { close(sent) })), url, nil); err == nil {
			t.Error("连接被拒绝却返回成功")
		}
	}()
	select {
	case <-sent:
	case <-time.After(orderDeadline):
		t.Fatal("第一次尝试失败后没有放行")
	}
}
