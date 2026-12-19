// Package mediahost 是对照测试用的 HTTP 媒体源：被测服务通过 HTTP 取一个 MP4 文件，
// 给 getSnap 这类「去拉一个地址」的接口当来源。它能精确控制来源的表现：正常、慢速（放行前一直不回）、
// 挂起（永不回）、中途失效，不存在的路径回 404，还能数每个路径被请求了几次、有几个请求已经结束，
// 让用例不靠固定等待就能知道被测服务什么时候来取了、什么时候断开了。
package mediahost

import (
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// PathOK 是始终正常的路径。
	PathOK = "/ok.mp4"
	// PathFlaky 正常，直到调用 Break 之后一律回 404，用来模拟来源中途失效。
	PathFlaky = "/flaky.mp4"
	// PathSlow 在 Release 之前收到请求后一直不回，放行后正常。
	PathSlow = "/slow.mp4"
	// PathHang 收到请求后永远不回，直到对端断开。
	PathHang = "/hang.mp4"

	// pollInterval 是等待请求到达或结束时的轮询间隔。
	pollInterval = 20 * time.Millisecond
	// readHeaderTimeout 是读请求头的上限，防止异常连接一直占着。
	readHeaderTimeout = 10 * time.Second
	// dockerHost 是 Docker 容器里访问宿主机用的主机名，官方版在容器里运行。
	dockerHost = "host.docker.internal"
	// loopbackHost 是 Go 版（在本机运行）访问媒体源用的地址。
	loopbackHost = "127.0.0.1"
)

// Host 是一个测试台上的 HTTP 媒体源，监听所有网卡（容器要能连进来），测试结束自动关闭。
type Host struct {
	ln   net.Listener
	srv  *http.Server
	file string

	mu      sync.Mutex
	hits    map[string]int
	queries map[string][]string
	ended   map[string]int
	broken  bool
	release chan struct{}
	once    sync.Once
}

// Start 启动媒体源，所有可播放的路径都返回 mp4 这个文件。
func Start(t *testing.T, mp4 string) *Host {
	t.Helper()
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("媒体源监听失败: %v", err)
	}
	h := &Host{ln: ln, file: mp4, hits: map[string]int{}, queries: map[string][]string{}, ended: map[string]int{}, release: make(chan struct{})}
	mux := http.NewServeMux()
	mux.HandleFunc(PathOK, h.serveOK)
	mux.HandleFunc(PathFlaky, h.serveFlaky)
	mux.HandleFunc(PathSlow, h.serveSlow)
	mux.HandleFunc(PathHang, h.serveHang)
	mux.HandleFunc("/", h.serveOther)
	h.srv = &http.Server{Handler: mux, ReadHeaderTimeout: readHeaderTimeout}
	go func() {
		_ = h.srv.Serve(ln) // 尽力清理：服务随测试结束关闭，Serve 返回的只有关闭原因
	}()
	t.Cleanup(func() {
		h.releaseOnce()
		_ = h.srv.Close() // 尽力清理：测试结束强制关闭，已关闭也不影响结果
	})
	return h
}

// URL 返回被测服务访问 path 要用的完整地址：官方版在容器里，要用宿主机的 Docker 主机名；Go 版在本机，用回环地址。
func (h *Host) URL(target harness.Target, path string) string {
	host := loopbackHost
	if target == harness.TargetOracle {
		host = dockerHost
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(h.ln.Addr().(*net.TCPAddr).Port)) + path
}

// TotalHits 返回所有路径（包括没有登记、回 404 的路径）收到的请求总数。
func (h *Host) TotalHits() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	total := 0
	for _, n := range h.hits {
		total += n
	}
	return total
}

// Hits 返回 path 到目前为止收到的请求次数。
func (h *Host) Hits(path string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hits[path]
}

// Queries 返回 path 收到的每个请求的查询串（按到达顺序），用来确认被测服务发出的地址到底是什么样。
func (h *Host) Queries(path string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.queries[path])
}

// Ended 返回 path 的请求里已经结束（正常回完或者对端断开）的次数，只统计 PathSlow 和 PathHang。
func (h *Host) Ended(path string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ended[path]
}

// WaitHits 等到 path 的请求次数达到 n，超时返回 false；用轮询代替固定等待。
func (h *Host) WaitHits(path string, n int, timeout time.Duration) bool {
	return poll(timeout, func() bool { return h.Hits(path) >= n })
}

// WaitEnded 等到 path 的结束次数达到 n，超时返回 false；对端（ffmpeg）被杀死后连接断开，会在这里体现出来。
func (h *Host) WaitEnded(path string, n int, timeout time.Duration) bool {
	return poll(timeout, func() bool { return h.Ended(path) >= n })
}

// poll 每隔 pollInterval 检查一次 ok，到 timeout 还不成立就返回 false。
func poll(timeout time.Duration, ok func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ok() {
			return true
		}
		time.Sleep(pollInterval)
	}
	return ok()
}

// Break 让 PathFlaky 从现在起回 404。
func (h *Host) Break() {
	h.mu.Lock()
	h.broken = true
	h.mu.Unlock()
}

// Release 放行 PathSlow：之前被挡住的和以后到达的请求都正常回复。
func (h *Host) Release() { h.releaseOnce() }

// releaseOnce 只关闭一次放行通道，Release 和测试清理都会调用。
func (h *Host) releaseOnce() { h.once.Do(func() { close(h.release) }) }

// count 给 path 的请求计数加一，并记下这次请求的查询串。
func (h *Host) count(path string, r *http.Request) {
	h.mu.Lock()
	h.hits[path]++
	h.queries[path] = append(h.queries[path], r.URL.RawQuery)
	h.mu.Unlock()
}

// finish 给 path 的结束计数加一。
func (h *Host) finish(path string) {
	h.mu.Lock()
	h.ended[path]++
	h.mu.Unlock()
}

// serveOther 处理没有登记的路径：照样计数，回 404。被测服务访问一个不存在的来源地址时，用计数就能看出它来取过。
func (h *Host) serveOther(w http.ResponseWriter, r *http.Request) {
	h.count(r.URL.Path, r)
	http.NotFound(w, r)
}

// serveOK 正常回复 MP4 文件（支持 Range，ffmpeg 读 MP4 要用）。
func (h *Host) serveOK(w http.ResponseWriter, r *http.Request) {
	h.count(PathOK, r)
	http.ServeFile(w, r, h.file)
}

// serveFlaky 在 Break 之前正常回复，之后回 404。
func (h *Host) serveFlaky(w http.ResponseWriter, r *http.Request) {
	h.count(PathFlaky, r)
	h.mu.Lock()
	broken := h.broken
	h.mu.Unlock()
	if broken {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, h.file)
}

// serveSlow 先记下请求到达，等到放行（或对端断开）再正常回复。
func (h *Host) serveSlow(w http.ResponseWriter, r *http.Request) {
	h.count(PathSlow, r)
	defer h.finish(PathSlow)
	select {
	case <-h.release:
	case <-r.Context().Done():
		return
	}
	http.ServeFile(w, r, h.file)
}

// serveHang 记下请求到达后一直不回，直到对端断开。
func (h *Host) serveHang(_ http.ResponseWriter, r *http.Request) {
	h.count(PathHang, r)
	defer h.finish(PathHang)
	<-r.Context().Done()
}
