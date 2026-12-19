package shell

import (
	"strings"
	"testing"
	"time"
)

// manyLines 是提前输入的行数：比一个小队列能放下的多得多，用来暴露「按队列串行校验」这类设计的卡死。
const manyLines = 40

// closeWithin 关闭服务并要求在 testWait 内返回：会话 goroutine 卡住时 Close 会一直等下去，这里把它变成失败。
func closeWithin(t *testing.T, srv *Server) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- srv.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Close 失败: %v", err)
		}
	case <-time.After(testWait):
		t.Fatal("Close 没有在限定时间内返回")
	}
}

// TestSession_typeAheadManyLines 校验还没回来时一次收到很多行：官方版对每一行各问一次 Hook，
// 每次的结果都回给客户端；之后关闭服务也不能被这条会话拖住。
func TestSession_typeAheadManyLines(t *testing.T) {
	auth := &recordAuth{}
	srv, addr := startTestServer(t, Options{Auth: auth})
	c := dialShell(t, addr)
	c.send("admin\r\n" + strings.Repeat("p\r\n", manyLines))
	waitFor(t, "每一行提前输入都发起了 Hook 校验", func() bool { return auth.calls.Load() == manyLines })
	c.readCount("欢迎来到", manyLines)
	closeWithin(t, srv)
}

// TestSession_typeAheadHooksAreConcurrent 前一个 Hook 还没回来时，后面几行提前输入的 Hook 也要发出去：
// 官方版是并发发出的，不是排队一个一个问。
func TestSession_typeAheadHooksAreConcurrent(t *testing.T) {
	const lines = 5
	auth := &recordAuth{gate: make(chan struct{})}
	srv, addr := startTestServer(t, Options{Auth: auth})
	c := dialShell(t, addr)
	c.send("admin\r\n" + strings.Repeat("p\r\n", lines))
	waitFor(t, "所有 Hook 校验都已发出且都在等待", func() bool { return auth.calls.Load() == lines })
	close(auth.gate)
	c.readCount("欢迎来到", lines)
	closeWithin(t, srv)
}

// TestSession_closeWhileHooksPending 校验还没回来时关闭服务：Close 要能返回，不能等 Hook。
func TestSession_closeWhileHooksPending(t *testing.T) {
	auth := &recordAuth{gate: make(chan struct{})}
	srv, addr := startTestServer(t, Options{Auth: auth})
	c := dialShell(t, addr)
	c.send("admin\r\nsecret\r\n")
	waitFor(t, "Hook 校验已发出", func() bool { return auth.calls.Load() == 1 })
	closeWithin(t, srv)
	c.expectClosed()
}
