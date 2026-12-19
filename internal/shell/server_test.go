package shell

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/netx"
)

// newTestServer 创建一个还没有开始监听的服务，测试结束时自动关闭；没给的配置和会话登记表用新建的。
// 配置对象特意不补：「没有配置对象」是要测的情形，由用例自己决定给不给。
func newTestServer(t *testing.T, opts Options) *Server {
	t.Helper()
	if opts.Sessions == nil {
		opts.Sessions = netx.NewRegistry()
	}
	srv := NewServer(context.Background(), opts)
	t.Cleanup(func() {
		_ = srv.Close() // 尽力清理：测试可能已经主动关过
	})
	return srv
}

// limitConfig 返回把 shell.maxReqSize 设成 value 的配置。
func limitConfig(t *testing.T, value string) *config.Config {
	t.Helper()
	cfg := config.New()
	updateLimit(t, cfg, value)
	return cfg
}

// updateLimit 把已有配置里的 shell.maxReqSize 改成 value，模拟运行中用接口改配置。
func updateLimit(t *testing.T, cfg *config.Config, value string) {
	t.Helper()
	if _, err := cfg.Update(map[string]string{keyMaxReqSize: value}, nil, filepath.Join(t.TempDir(), "config.ini")); err != nil {
		t.Fatal(err)
	}
}

// TestServer_maxReqSize 单次请求的大小上限读 shell.maxReqSize，按无符号 32 位整数解释（负数回绕成很大的值）；
// 没有配置对象时用默认的 1024；运行中改配置，下一次判断立刻用新值。
func TestServer_maxReqSize(t *testing.T) {
	if got := newTestServer(t, Options{}).maxReqSize(); got != defaultMaxReqSize {
		t.Errorf("没有配置对象时上限 = %d，期望 %d", got, defaultMaxReqSize)
	}
	cases := []struct {
		value string
		want  uint64
	}{{"1024", 1024}, {"2048", 2048}, {"0", 0}, {"-5", 4294967291}}
	for _, tc := range cases {
		if got := newTestServer(t, Options{Config: limitConfig(t, tc.value)}).maxReqSize(); got != tc.want {
			t.Errorf("shell.maxReqSize=%s 时上限 = %d，期望 %d", tc.value, got, tc.want)
		}
	}
	cfg := config.New()
	srv := newTestServer(t, Options{Config: cfg})
	updateLimit(t, cfg, "64")
	if got := srv.maxReqSize(); got != 64 {
		t.Errorf("改配置后上限 = %d，期望 64", got)
	}
}

// freePort 找一个当前空闲的回环端口：先监听再关掉，把端口号留给被测的服务。
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close() //nolint:errcheck // 尽力清理：只是为了拿到端口号
	return ln.Addr().(*net.TCPAddr).Port
}

// TestServer_startAndClose Start 在指定地址上监听并接受连接，Close 关闭监听和所有连接，重复关闭不出错。
func TestServer_startAndClose(t *testing.T) {
	srv := newTestServer(t, Options{})
	port := freePort(t)
	if err := srv.Start("127.0.0.1", port); err != nil {
		t.Fatalf("Start 失败: %v", err)
	}
	c := dialShell(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	closeWithin(t, srv)
	c.expectClosed()
	closeWithin(t, srv)
}

// TestServer_startPortInUse 端口已经被别的程序占用时 Start 返回错误，不会悄悄失败。
func TestServer_startPortInUse(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close() //nolint:errcheck // 尽力清理：测试结束释放端口
	srv := newTestServer(t, Options{})
	if err := srv.Start("127.0.0.1", ln.Addr().(*net.TCPAddr).Port); err == nil {
		t.Fatal("端口被占用时应该返回错误")
	}
}

// TestServer_lookup 按名字查内置命令：找得到的返回命令，找不到返回 nil。
func TestServer_lookup(t *testing.T) {
	srv := newTestServer(t, Options{})
	if cmd := srv.lookup("help"); cmd == nil || cmd.name != "help" {
		t.Errorf("查找 help 失败: %v", cmd)
	}
	if cmd := srv.lookup("not_exist"); cmd != nil {
		t.Errorf("不存在的命令应返回 nil: %v", cmd)
	}
}

// failingListener 是 Accept 一定失败的监听器，用来模拟监听器出现不可恢复的错误。
type failingListener struct{ err error }

// Accept 总是返回构造时给的错误。
func (l failingListener) Accept() (net.Conn, error) { return nil, l.err }

// Close 什么也不用做。
func (failingListener) Close() error { return nil }

// Addr 返回一个固定的假地址。
func (failingListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1} }

// logBuffer 是可以被多个 goroutine 同时写的日志缓冲。
type logBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

// Write 追加一段日志文字。
func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String 返回到目前为止的全部日志文字。
func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureLogs 把默认日志临时改成写进缓冲，测试结束时恢复，返回这个缓冲。
func captureLogs(t *testing.T) *logBuffer {
	t.Helper()
	buf := &logBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

// TestServer_serveLogsFatalError 监听器出现不可恢复的错误时，服务退出并记一条错误日志，不会悄悄停掉。
func TestServer_serveLogsFatalError(t *testing.T) {
	logs := captureLogs(t)
	srv := newTestServer(t, Options{})
	srv.serve(failingListener{err: errors.New("boom")})
	if out := logs.String(); !strings.Contains(out, "Shell 服务异常退出") || !strings.Contains(out, "boom") {
		t.Errorf("应该记录服务异常退出和原因，得到 %q", out)
	}
}

// TestServer_serveQuietOnClose 正常关闭服务时 serve 安静地返回，不记错误日志。
func TestServer_serveQuietOnClose(t *testing.T) {
	logs := captureLogs(t)
	srv := newTestServer(t, Options{})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		srv.serve(ln)
		close(done)
	}()
	closeWithin(t, srv)
	select {
	case <-done:
	case <-time.After(testWait):
		t.Fatal("关闭服务后 serve 没有返回")
	}
	if out := logs.String(); strings.Contains(out, "异常退出") {
		t.Errorf("正常关闭不应该记错误日志: %q", out)
	}
}

// TestServer_serveAfterClose 服务已经关闭才开始 serve（Start 之后马上 Close 时会这样）：serve 直接返回、不记错误日志，
// 并且把这个还没交给服务管理的监听器关掉，端口不会一直被占着。
func TestServer_serveAfterClose(t *testing.T) {
	logs := captureLogs(t)
	srv := newTestServer(t, Options{})
	closeWithin(t, srv)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := ln.(*net.TCPListener).SetDeadline(time.Now().Add(testWait)); err != nil {
		t.Fatal(err) // 先设时限：万一 serve 没关监听器，下面的 Accept 会超时失败，而不是一直卡着
	}
	srv.serve(ln)
	if _, err := ln.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("监听器应该已经被关掉，Accept 返回 %v", err)
	}
	if out := logs.String(); strings.Contains(out, "异常退出") {
		t.Errorf("服务已关闭不应该记错误日志: %q", out)
	}
}

// TestOptions_idleTimeout 空闲时长没指定（零值）时用官方版的 5 分钟，指定了就用指定的。
func TestOptions_idleTimeout(t *testing.T) {
	if got := (Options{}).idleTimeout(); got != defaultIdleTimeout || defaultIdleTimeout != 300*time.Second {
		t.Errorf("默认空闲时长 = %v，期望 5 分钟", got)
	}
	if got := (Options{IdleTimeout: time.Second}).idleTimeout(); got != time.Second {
		t.Errorf("指定的空闲时长 = %v，期望 1s", got)
	}
}
