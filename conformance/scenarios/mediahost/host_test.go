package mediahost

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// sampleBody 是测试里当「MP4 文件」的内容，只要能原样取回就行。
	sampleBody = "not-really-an-mp4"
	// waitLong 是等待事件的上限；waitShort 是证明「某事没有发生」时的观察时间。
	waitLong  = 5 * time.Second
	waitShort = 200 * time.Millisecond
)

// newTestHost 用一个小文件启动媒体源，返回媒体源。
func newTestHost(t *testing.T) *Host {
	t.Helper()
	file := filepath.Join(t.TempDir(), "sample.mp4")
	if err := os.WriteFile(file, []byte(sampleBody), 0o600); err != nil {
		t.Fatal(err)
	}
	return Start(t, file)
}

// fetch 取 path，返回状态码和正文；ctx 取消会中断请求。
func fetch(ctx context.Context, t *testing.T, h *Host, path string) (int, string, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.URL(harness.TargetGo, path), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), err
}

// TestHost_okAndFlaky 正常路径原样回文件并计数；Break 之后失效路径回 404，正常路径不受影响；未知路径回 404 但照样计数。
func TestHost_okAndFlaky(t *testing.T) {
	h := newTestHost(t)
	ctx := t.Context()
	for _, path := range []string{PathOK, PathFlaky} {
		if code, body, err := fetch(ctx, t, h, path); err != nil || code != http.StatusOK || body != sampleBody {
			t.Fatalf("%s: code=%d body=%q err=%v", path, code, body, err)
		}
	}
	h.Break()
	if code, _, err := fetch(ctx, t, h, PathFlaky); err != nil || code != http.StatusNotFound {
		t.Fatalf("Break 之后: code=%d err=%v，期望 404", code, err)
	}
	if code, _, err := fetch(ctx, t, h, PathOK); err != nil || code != http.StatusOK {
		t.Fatalf("Break 不应影响正常路径: code=%d err=%v", code, err)
	}
	if code, _, err := fetch(ctx, t, h, "/none.mp4?q=1"); err != nil || code != http.StatusNotFound {
		t.Fatalf("未知路径: code=%d err=%v，期望 404", code, err)
	}
	if h.Hits(PathOK) != 2 || h.Hits(PathFlaky) != 2 || h.Hits("/none.mp4") != 1 || h.TotalHits() != 5 {
		t.Fatalf("计数 ok=%d flaky=%d none=%d total=%d，期望 2、2、1、5",
			h.Hits(PathOK), h.Hits(PathFlaky), h.Hits("/none.mp4"), h.TotalHits())
	}
	if got := h.Queries("/none.mp4"); !slices.Equal(got, []string{"q=1"}) {
		t.Fatalf("未知路径的查询串 = %q", got)
	}
}

// TestHost_recordsQueries 每个请求的查询串按到达顺序记下来，没有查询串记成空串，别的路径互不影响。
func TestHost_recordsQueries(t *testing.T) {
	h := newTestHost(t)
	for _, path := range []string{PathOK + "?a=1&b=%20x", PathOK, PathFlaky + "?z=9"} {
		if code, _, err := fetch(t.Context(), t, h, path); err != nil || code != http.StatusOK {
			t.Fatalf("%s: code=%d err=%v", path, code, err)
		}
	}
	if got := h.Queries(PathOK); !slices.Equal(got, []string{"a=1&b=%20x", ""}) {
		t.Fatalf("ok 的查询串 = %q", got)
	}
	if got := h.Queries(PathFlaky); !slices.Equal(got, []string{"z=9"}) {
		t.Fatalf("flaky 的查询串 = %q", got)
	}
	if got := h.Queries(PathSlow); len(got) != 0 {
		t.Fatalf("没有请求过的路径应当没有记录，得到 %q", got)
	}
}

// TestHost_slowWaitsForRelease 慢速路径在放行前一直不回，放行后才回文件；到达计数在放行前就能看到。
func TestHost_slowWaitsForRelease(t *testing.T) {
	h := newTestHost(t)
	type result struct {
		code int
		body string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		code, body, err := fetch(t.Context(), t, h, PathSlow)
		done <- result{code, body, err}
	}()
	if !h.WaitHits(PathSlow, 1, waitLong) {
		t.Fatal("慢速路径的请求没有到达")
	}
	select {
	case r := <-done:
		t.Fatalf("放行前不应有回复: %+v", r)
	case <-time.After(waitShort):
	}
	h.Release()
	h.Release() // 重复放行不应 panic
	select {
	case r := <-done:
		if r.err != nil || r.code != http.StatusOK || r.body != sampleBody {
			t.Fatalf("放行后: %+v", r)
		}
	case <-time.After(waitLong):
		t.Fatal("放行后没有回复")
	}
	if !h.WaitEnded(PathSlow, 1, waitLong) {
		t.Fatal("放行后请求应当结束")
	}
}

// TestHost_hangEndsWhenClientLeaves 挂起路径永不回复，对端断开后请求才算结束。
func TestHost_hangEndsWhenClientLeaves(t *testing.T) {
	h := newTestHost(t)
	ctx, cancel := context.WithCancel(t.Context())
	errc := make(chan error, 1)
	go func() {
		_, _, err := fetch(ctx, t, h, PathHang)
		errc <- err
	}()
	if !h.WaitHits(PathHang, 1, waitLong) {
		t.Fatal("挂起路径的请求没有到达")
	}
	if h.WaitEnded(PathHang, 1, waitShort) {
		t.Fatal("对端还在等，请求不应结束")
	}
	cancel()
	if err := <-errc; err == nil {
		t.Fatal("取消后客户端应当报错")
	}
	if !h.WaitEnded(PathHang, 1, waitLong) {
		t.Fatal("对端断开后请求应当结束")
	}
}

// TestHost_urlByTarget 官方版在容器里要用 Docker 主机名访问宿主机，Go 版用回环地址；端口都是媒体源的监听端口。
func TestHost_urlByTarget(t *testing.T) {
	h := newTestHost(t)
	oracle := h.URL(harness.TargetOracle, PathOK)
	local := h.URL(harness.TargetGo, PathOK)
	port := local[len("http://127.0.0.1"):]
	if local != "http://127.0.0.1"+port || oracle != "http://host.docker.internal"+port {
		t.Fatalf("oracle=%q go=%q", oracle, local)
	}
}
