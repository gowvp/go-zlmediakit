package httpclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// TestDownload_resume 断点续传：已有文件时发 Range，按上游 ab 模式把重叠的一个字节追加到末尾。
func TestDownload_resume(t *testing.T) {
	body := []byte("hello world")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "bytes=4-" {
			w.WriteHeader(http.StatusPartialContent)
			if _, err := w.Write(body[4:]); err != nil {
				t.Error(err)
			}
			return
		}
		if _, err := w.Write(body); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	path := filepath.Join(dir, "f.bin")
	if err := os.WriteFile(path, body[:5], 0o644); err != nil {
		t.Fatal(err)
	}
	if err := New().Download(context.Background(), srv.URL, path, true); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "helloo world" {
		t.Fatalf("got=%q err=%v", got, err)
	}
}

// TestDownload_badStatus 非 200/206 返回官方错误文字。
func TestDownload_badStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	path := filepath.Join(t.TempDir(), "f")
	if err := New().Download(context.Background(), srv.URL, path, false); err == nil || err.Error() != "bad http status: 404" {
		t.Fatalf("err=%v", err)
	}
}

// TestDownload_start 验证本地文件不存在时也从零续传，重定向后仍保留 Range。
func TestDownload_start(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/data", http.StatusFound)
			return
		}
		if r.Header.Get("Range") != "bytes=0-" {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.WriteHeader(http.StatusPartialContent)
		if _, err := w.Write([]byte("data")); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	path := filepath.Join(t.TempDir(), "new.dat")
	if err := New().Download(t.Context(), srv.URL, path, true); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "data" {
		t.Fatalf("内容 %q 错误 %v", data, err)
	}
}

// TestDownload_defaultPath 检查空路径对应的目录与固定摘要，不在程序目录里写测试数据。
func TestDownload_defaultPath(t *testing.T) {
	p, err := downloadPath("abc", "")
	if err != nil || filepath.Base(filepath.Dir(p)) != "HttpDownloader" || filepath.Base(p) != "900150983cd24fb0d6963f7d28e17f72" {
		t.Fatalf("默认路径 %q 错误 %v", p, err)
	}
}
