package shell

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hook"
)

// testWait 是单元测试等待网络事件的兜底时间：到点还没等到就判失败，事件先到就立刻往下走。
const testWait = 5 * time.Second

// loginCall 是鉴权桩记下的一次校验请求。
type loginCall struct {
	session hook.Session
	user    string
	passwd  string
}

// recordAuth 是记录每次登录校验的鉴权桩：按固定结果回应；设了 gate 就先卡住，模拟还没回来的 Hook。
type recordAuth struct {
	result string        // 每次校验返回的失败原因，空串表示放行
	gate   chan struct{} // 非空时，校验要等它被关闭（或服务关闭）才回应
	calls  atomic.Int32  // 已经发起的校验次数

	mu   sync.Mutex
	seen []loginCall // 每次校验的内容，按发起的先后
}

// ShellLoginEnabled 恒为开启：桩只用来模拟配置了 on_shell_login 的情况。
func (a *recordAuth) ShellLoginEnabled() bool { return true }

// ShellLogin 记一次调用，等 gate 放行（服务关闭时提前结束）后回应固定结果。
func (a *recordAuth) ShellLogin(ctx context.Context, s hook.Session, user, passwd string) string {
	a.mu.Lock()
	a.seen = append(a.seen, loginCall{session: s, user: user, passwd: passwd})
	a.mu.Unlock()
	a.calls.Add(1)
	if a.gate != nil {
		select {
		case <-a.gate:
		case <-ctx.Done():
		}
	}
	return a.result
}

// call 返回第 i 次校验的内容；还没有这一次就让测试失败。
func (a *recordAuth) call(t *testing.T, i int) loginCall {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if i >= len(a.seen) {
		t.Fatalf("只有 %d 次校验，没有第 %d 次", len(a.seen), i)
	}
	return a.seen[i]
}

// startTestServer 在回环随机端口上启动一个 Shell 服务并返回它和监听地址；测试结束时自动关闭。
func startTestServer(t *testing.T, opts Options) (*Server, string) {
	t.Helper()
	if opts.Config == nil {
		opts.Config = config.New()
	}
	srv := newTestServer(t, opts)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.serve(ln)
	return srv, ln.Addr().String()
}

// testConn 是测试用的 Shell 客户端：把读到的内容累积起来，方便按「读到某段文字为止」断言。
type testConn struct {
	t    *testing.T
	conn net.Conn
	got  strings.Builder
}

// dialShell 连上服务并读掉登录横幅，测试结束时自动关闭连接。
func dialShell(t *testing.T, addr string) *testConn {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = conn.Close() // 尽力清理：服务端可能已经先关了
	})
	c := &testConn{t: t, conn: conn}
	c.readUntil("login: ")
	return c
}

// send 把一段文字原样写给服务端。
func (c *testConn) send(text string) {
	c.t.Helper()
	if _, err := io.WriteString(c.conn, text); err != nil {
		c.t.Fatalf("写入失败: %v", err)
	}
}

// readUntil 一直读到累积内容里出现 want，超过 testWait 还没出现就判失败。
func (c *testConn) readUntil(want string) {
	c.t.Helper()
	c.readCount(want, 1)
}

// readCount 一直读到累积内容里 want 出现了 n 次，超过 testWait 还没凑够就判失败。
func (c *testConn) readCount(want string, n int) {
	c.t.Helper()
	if err := c.conn.SetReadDeadline(time.Now().Add(testWait)); err != nil {
		c.t.Fatal(err)
	}
	buf := make([]byte, 4096)
	for strings.Count(c.got.String(), want) < n {
		m, err := c.conn.Read(buf)
		c.got.Write(buf[:m])
		if err != nil {
			c.t.Fatalf("等 %q 出现 %d 次时读取失败: %v，已收到 %q", want, n, err, c.got.String())
		}
	}
}

// expectClosed 等服务端关闭连接：读到 EOF 或连接被重置都算，读到别的错误（如超时）判失败。
func (c *testConn) expectClosed() {
	c.t.Helper()
	if err := c.conn.SetReadDeadline(time.Now().Add(testWait)); err != nil {
		c.t.Fatal(err)
	}
	buf := make([]byte, 4096)
	for {
		m, err := c.conn.Read(buf)
		c.got.Write(buf[:m])
		if err == nil {
			continue
		}
		if errors.Is(err, os.ErrDeadlineExceeded) {
			c.t.Fatalf("连接没有被服务端关闭，已收到 %q", c.got.String())
		}
		return
	}
}

// clientStep 是 runClient 脚本里的一步：先发 send（可以为空），再读到 want 出现为止（可以为空，表示不等）。
type clientStep struct{ send, want string }

// runClient 连上服务，等登录横幅，按脚本一步步走，最后等服务端关闭连接。
// 出错以返回值给出而不调用 t.Fatal，所以可以在测试之外的 goroutine 里并发使用。
func runClient(addr string, steps []clientStep) error {
	conn, err := net.DialTimeout("tcp", addr, testWait)
	if err != nil {
		return err
	}
	defer conn.Close() //nolint:errcheck // 尽力清理：客户端用完即关
	if err := conn.SetDeadline(time.Now().Add(testWait)); err != nil {
		return err
	}
	pending := ""
	for _, st := range append([]clientStep{{want: "login: "}}, steps...) {
		if _, err := io.WriteString(conn, st.send); err != nil {
			return err
		}
		if pending, err = readPast(conn, pending, st.want); err != nil {
			return fmt.Errorf("发 %q 后等 %q: %w", st.send, st.want, err)
		}
	}
	if _, err := io.Copy(io.Discard, conn); err != nil {
		return fmt.Errorf("等服务端关闭连接: %w", err)
	}
	return nil
}

// readPast 在 pending（已经读到但还没用掉的内容）后面继续读，直到出现 want，返回 want 之后剩下的内容。
func readPast(conn net.Conn, pending, want string) (string, error) {
	buf := make([]byte, 4096)
	for {
		if i := strings.Index(pending, want); i >= 0 {
			return pending[i+len(want):], nil
		}
		n, err := conn.Read(buf)
		pending += string(buf[:n])
		if err != nil {
			return pending, fmt.Errorf("%w，已收到 %q", err, pending)
		}
	}
}

// waitFor 轮询 cond 直到为真，超过 testWait 判失败；轮询间隔很短，不依赖固定的睡眠时长。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(testWait)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("等待超时：%s", what)
		}
		time.Sleep(2 * time.Millisecond) //nolint:forbidigo // 轮询间隔，不是等结果的固定休眠
	}
}
