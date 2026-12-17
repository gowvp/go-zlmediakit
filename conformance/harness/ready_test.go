package harness

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeReadyServer 是 waitServerReady 单元测试用的 Server 替身，可按用例控制 Alive 与日志。
type fakeReadyServer struct {
	httpBase string
	secret   string
	logs     string
	aliveErr error
}

// Target 固定返回 Go 目标，本测试不区分 oracle。
func (f *fakeReadyServer) Target() Target { return TargetGo }

// Ports 返回空端口块，就绪轮询不依赖具体端口。
func (f *fakeReadyServer) Ports() Ports { return Ports{} }

// Secret 返回用于拼接 getApiList 的 secret 参数。
func (f *fakeReadyServer) Secret() string { return f.secret }

// HTTPBaseURL 指向 httptest 或占位地址。
func (f *fakeReadyServer) HTTPBaseURL() string { return f.httpBase }

// WorkDir 返回空字符串，假服务无工作目录。
func (f *fakeReadyServer) WorkDir() string { return "" }

// ConfigPath 返回空字符串，假服务无配置文件路径。
func (f *fakeReadyServer) ConfigPath() string { return "" }

// Logs 返回测试注入的日志片段，用于断言错误附带日志。
func (f *fakeReadyServer) Logs() string { return f.logs }

// Alive 返回测试预设的生命周期错误，模拟进程提前退出。
func (f *fakeReadyServer) Alive() error { return f.aliveErr }

// Close 空实现，假服务无需释放资源。
func (f *fakeReadyServer) Close(context.Context) error { return nil }

// CopyFrom 空实现，就绪测试不拷贝文件。
func (f *fakeReadyServer) CopyFrom(context.Context, string, string) error { return nil }

// TestWaitServerReady_success getApiList 返回 200 时应立即成功。
func TestWaitServerReady_success(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "getApiList") {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(ts.Close)
	srv := &fakeReadyServer{httpBase: ts.URL, secret: "s", logs: "ok-log"}
	if err := waitServerReady(srv); err != nil {
		t.Fatal(err)
	}
}

// TestWaitServerReady_exitEarly 进程已退出时应立即失败（远小于超时），错误含「已退出」与日志片段。
func TestWaitServerReady_exitEarly(t *testing.T) {
	srv := &fakeReadyServer{
		httpBase: "http://127.0.0.1:1",
		secret:   "s",
		logs:     "exit-marker-log",
		aliveErr: fmt.Errorf("测试进程已退出"),
	}
	start := time.Now()
	err := waitServerReadyWith(srv, 10*time.Second, 50*time.Millisecond)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("应失败")
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("提前退出应快速失败，耗时 %v", elapsed)
	}
	msg := err.Error()
	if !strings.Contains(msg, "已退出") || !strings.Contains(msg, "exit-marker-log") {
		t.Fatalf("err=%v", err)
	}
}

// TestTailLogs 表驱动验证日志按字节截尾的行为与上限边界。
func TestTailLogs(t *testing.T) {
	limit := readyLogTailBytes
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "不超长原样", in: "short-log", want: "short-log"},
		{name: "超长只保留末尾", in: strings.Repeat("x", limit+20), want: strings.Repeat("x", limit)},
		{name: "恰好等于上限", in: strings.Repeat("y", limit), want: strings.Repeat("y", limit)},
		{name: "空串", in: "", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tailLogs(tc.in, limit)
			if got != tc.want {
				t.Fatalf("len(got)=%d len(want)=%d", len(got), len(tc.want))
			}
		})
	}
}

// TestWaitServerReady_timeout 超时时错误应附带日志文本。
func TestWaitServerReady_timeout(t *testing.T) {
	srv := &fakeReadyServer{
		httpBase: "http://127.0.0.1:1",
		secret:   "s",
		logs:     "timeout-log-tail",
	}
	err := waitServerReadyWith(srv, 500*time.Millisecond, 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "timeout-log-tail") {
		t.Fatalf("err=%v", err)
	}
}

// TestWaitServerReady_retriesUntilOK 非 200 的 getApiList 应继续轮询直到 200。
func TestWaitServerReady_retriesUntilOK(t *testing.T) {
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "getApiList") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		n := hits.Add(1)
		if n < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(ts.Close)
	srv := &fakeReadyServer{httpBase: ts.URL, secret: "s"}
	if err := waitServerReadyWith(srv, 5*time.Second, 30*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if hits.Load() < 3 {
		t.Fatalf("请求次数=%d want >= 3", hits.Load())
	}
}

// TestWaitServerReady_failsOnPersistent500 持续 500 时超时错误应含 status=500 与日志片段。
func TestWaitServerReady_failsOnPersistent500(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "getApiList") {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(ts.Close)
	srv := &fakeReadyServer{httpBase: ts.URL, secret: "s", logs: "five-hundred-log"}
	err := waitServerReadyWith(srv, 400*time.Millisecond, 40*time.Millisecond)
	if err == nil {
		t.Fatal("应超时失败")
	}
	msg := err.Error()
	if !strings.Contains(msg, "status=500") || !strings.Contains(msg, "five-hundred-log") {
		t.Fatalf("err=%v", err)
	}
}
