package httpclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// TestRequester_retry 网络失败时按次数重试。
func TestRequester_retry(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) < 3 {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("不支持断开测试连接")
				return
			}
			c, _, err := hj.Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = c.Close() // 尽力清理：关闭连接以触发网络错误
			return
		}
		if _, err := w.Write([]byte(`{"ok":true}`)); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	r := NewRequester(New())
	r.MaxRetry = 3
	r.RetryDelay = 10 * time.Millisecond
	resp, err := r.Do(context.Background(), srv.URL, Options{})
	if err != nil || string(resp.Body) != `{"ok":true}` {
		t.Fatalf("resp=%v err=%v", resp, err)
	}
}

// TestParseJSON_loose 解析带注释的 JSON（与 API 回调一致）。
func TestParseJSON_loose(t *testing.T) {
	v, err := ParseJSON([]byte(`{"a":1 /*c*/}`))
	if err != nil {
		t.Fatal(err)
	}
	m, _ := v.(map[string]any)
	if m["a"] == nil {
		t.Fatalf("%v", m)
	}
}

// TestRequester_statusTimeout 区分已收到 HTTP 拒绝和等不到响应头两种故障。
func TestRequester_statusTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			<-r.Context().Done()
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		if _, err := w.Write([]byte("unauthorized")); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	req := NewRequester(nil)
	if resp, err := req.Do(t.Context(), srv.URL, Options{}); err != nil || resp.Status != http.StatusUnauthorized {
		t.Fatalf("鉴权返回 %v 错误 %v", resp, err)
	}
	if _, err := req.Do(t.Context(), srv.URL+"/slow", Options{CompleteTimeout: 100 * time.Millisecond}); err == nil || err.Error() != errTextCompleteTimeout {
		t.Fatalf("超时错误 %v", err)
	}
}
