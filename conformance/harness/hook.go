package harness

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	// maxHookBodyBytes 是单个 Hook 请求体允许的最大字节数，超出就断开连接，避免被无限灌数据。
	maxHookBodyBytes = 4 << 20

	// hookIdleTimeout 是 Hook 连接在两个请求之间允许空闲的时间，超时就断开。
	hookIdleTimeout = 30 * time.Second

	// hookDefaultBody 是没有脚本时的默认应答体，字段与上游 Hook 约定的成功应答一致。
	hookDefaultBody = `{"code":0,"msg":"success"}`

	// hookListenAll 是官方版用的监听地址：官方版在 Docker 容器里，经宿主机网关访问接收器，必须监听所有网卡。
	hookListenAll = "0.0.0.0:0"

	// hookListenLoopback 是 Go 版用的监听地址：Go 版在本机上直接访问 127.0.0.1，只监听回环地址。
	// 这样既不把接收器暴露到网络，也避免本机上别的回环监听拿到相同的端口号
	// （macOS 允许通配地址和回环地址同时占用一个端口号，连到该端口的连接会被分给回环地址那一个）。
	hookListenLoopback = "127.0.0.1:0"
)

// HookHandler 描述某 Hook 路径应返回的 HTTP 状态、头和正文。
type HookHandler struct {
	StatusCode int
	Headers    []Header
	Body       []byte

	// Delay 是收到请求后先等多久再写应答，用来模拟接收端响应太慢；零表示立即应答。
	Delay time.Duration
}

// HookCall 是接收到的一条 Hook 请求。
type HookCall struct {
	Method  string
	Target  string
	Version string
	Headers []Header
	Body    []byte
}

// Path 从 Target 里去掉查询串，得到 Hook 路径，便于按路径筛选。
func (c HookCall) Path() string {
	path, _, _ := strings.Cut(c.Target, "?")
	return path
}

// HookServer 用原始 TCP 解析 HTTP/1.x，记录收到的 Hook 请求，并按脚本应答。
type HookServer struct {
	mu          sync.Mutex
	records     []HookCall
	arrived     chan struct{}
	handlers    map[string]HookHandler
	listener    net.Listener
	wg          sync.WaitGroup
	closed      chan struct{}
	idleTimeout time.Duration
	logf        func(format string, args ...any)
}

// hookListenAddr 按目标选择 Hook 接收器的监听地址：官方版要让容器访问，监听所有网卡；Go 版只监听回环地址。
func hookListenAddr(target Target) string {
	if target == TargetOracle {
		return hookListenAll
	}
	return hookListenLoopback
}

// StartHookServer 按 ZLM_TARGET 选择监听地址，在随机端口启动 Hook 接收器，测试结束自动关闭。
func StartHookServer(t *testing.T) *HookServer {
	t.Helper()
	target, err := TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	return startHookServerAt(t, hookListenAddr(target), hookIdleTimeout, t.Logf)
}

// startHookServer 在回环地址启动接收器：空闲超时和日志函数可以替换，
// 单元测试里把超时改短来验证断开，用自己的日志函数来断言记了什么日志。
func startHookServer(t *testing.T, idleTimeout time.Duration, logf func(format string, args ...any)) *HookServer {
	t.Helper()
	return startHookServerAt(t, hookListenLoopback, idleTimeout, logf)
}

// startHookServerAt 是启动接收器的实现：监听地址、空闲超时和日志函数都由调用方指定。
func startHookServerAt(t *testing.T, addr string, idleTimeout time.Duration, logf func(format string, args ...any)) *HookServer {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("启动 Hook 监听失败: %v", err)
	}
	h := &HookServer{
		handlers:    make(map[string]HookHandler),
		arrived:     make(chan struct{}),
		listener:    ln,
		closed:      make(chan struct{}),
		idleTimeout: idleTimeout,
		logf:        logf,
	}
	h.wg.Go(h.acceptLoop)
	t.Cleanup(func() {
		close(h.closed)
		_ = ln.Close() // 尽力清理：测试结束关闭监听器
		h.wg.Wait()
	})
	return h
}

// acceptLoop 接受连接并为每条连接启动一个处理协程；监听器关闭后退出。
func (h *HookServer) acceptLoop() {
	for {
		conn, err := h.listener.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				h.logf("Hook 接收器停止接受连接: %v", err)
			}
			return
		}
		h.wg.Go(func() { h.serveConn(conn) })
	}
}

// serveConn 在单条连接上循环处理请求。两个请求之间空闲超过 idleTimeout、请求畸形、
// 请求体超限或应答里带 Connection: close 时关闭连接，其余情况保持长连接。
func (h *HookServer) serveConn(conn net.Conn) {
	defer func() {
		_ = conn.Close() // 尽力清理：连接处理结束
	}()
	br := bufio.NewReader(conn)
	for {
		if err := conn.SetReadDeadline(time.Now().Add(h.idleTimeout)); err != nil {
			return
		}
		req, err := readHTTPRequest(br, maxHookBodyBytes)
		if err != nil {
			h.logReadError(err)
			return
		}
		h.record(HookCall{Method: req.Method, Target: req.Target, Version: req.Version, Headers: req.Headers, Body: req.Body})
		keep, err := h.reply(conn, req.Target)
		if err != nil || !keep {
			return
		}
	}
}

// logReadError 记录读请求失败的原因；对端正常关闭连接和空闲超时都是预期情况，不记。
func (h *HookServer) logReadError(err error) {
	if netErr, ok := errors.AsType[net.Error](err); (ok && netErr.Timeout()) || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
		return
	}
	h.logf("Hook 接收器读请求失败，关闭连接: %v", err)
}

// record 保存一条 Hook 并唤醒所有在等它的 WaitFor。
func (h *HookServer) record(call HookCall) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, call)
	close(h.arrived)
	h.arrived = make(chan struct{})
}

// reply 按脚本给这条请求写应答，返回写完后连接是否继续保持。
func (h *HookServer) reply(conn net.Conn, target string) (bool, error) {
	path, _, _ := strings.Cut(target, "?")
	h.mu.Lock()
	handler, ok := h.handlers[path]
	h.mu.Unlock()
	if !ok {
		handler = HookHandler{
			Headers: []Header{{Name: "Content-Type", Value: "application/json"}, {Name: "Connection", Value: "close"}},
			Body:    []byte(hookDefaultBody),
		}
	}
	if handler.Delay > 0 && !h.waitOrClosed(handler.Delay) {
		return false, errors.New("Hook 接收器已关闭")
	}
	status := handler.StatusCode
	if status <= 0 {
		status = 200
	}
	if err := writeHTTPResponse(conn, status, "", handler.Headers, handler.Body); err != nil {
		return false, err
	}
	return !connectionClose(handler.Headers), nil
}

// waitOrClosed 等 d 这么久；接收器中途被关闭就提前返回 false，免得测试结束后还有协程在睡。
func (h *HookServer) waitOrClosed(d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-h.closed:
		return false
	}
}

// connectionClose 判断头里的 Connection 是否要求关闭连接。
func connectionClose(headers []Header) bool {
	for _, h := range headers {
		if strings.EqualFold(h.Name, "Connection") && strings.Contains(strings.ToLower(h.Value), "close") {
			return true
		}
	}
	return false
}

// BaseURL 返回 Hook 前缀 URL（含 /index/hook）。
func (h *HookServer) BaseURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d/index/hook", h.Port())
}

// Port 返回 Hook 监听端口号，供注入 config.ini 时拼回调地址。
func (h *HookServer) Port() int {
	addr, ok := h.listener.Addr().(*net.TCPAddr)
	if !ok {
		return 0
	}
	return addr.Port
}

// SetHandler 为指定 Hook 路径注册应答脚本。
func (h *HookServer) SetHandler(path string, handler HookHandler) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.handlers[path] = handler
}

// Records 返回当前已收到的全部 Hook 的副本，顺序就是到达顺序。
func (h *HookServer) Records() []HookCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]HookCall, len(h.records))
	copy(out, h.records)
	return out
}

// WaitFor 等到路径为 path 的 Hook 累计到 n 次，返回其中前 n 条；
// 靠到达通知唤醒而不是定时轮询，超过 timeout 还不够就返回带已收到情况的错误。
func (h *HookServer) WaitFor(path string, n int, timeout time.Duration) ([]HookCall, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		h.mu.Lock()
		matched := matchHookPath(h.records, path)
		seen := hookPaths(h.records)
		wake := h.arrived
		h.mu.Unlock()
		if len(matched) >= n {
			return matched[:n], nil
		}
		select {
		case <-wake:
		case <-timer.C:
			return nil, fmt.Errorf("等待 Hook %s 第 %d 次超时（%v），已收到该路径 %d 次，全部 Hook 路径依次为 %v",
				path, n, timeout, len(matched), seen)
		}
	}
}

// matchHookPath 按到达顺序挑出路径等于 path 的 Hook。
func matchHookPath(records []HookCall, path string) []HookCall {
	var out []HookCall
	for _, r := range records {
		if r.Path() == path {
			out = append(out, r)
		}
	}
	return out
}

// hookPaths 列出全部 Hook 的路径，超时报错时用来说明实际收到了什么。
func hookPaths(records []HookCall) []string {
	out := make([]string, len(records))
	for i, r := range records {
		out[i] = r.Path()
	}
	return out
}
