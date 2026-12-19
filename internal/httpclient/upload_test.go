package httpclient

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestUpload_multipart 上传字段与文件布局与官方 HttpMultiFormBody 一致。
func TestUpload_multipart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hello.bin")
	if err := os.WriteFile(path, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data; boundary=") {
			t.Errorf("content-type=%s", r.Header.Get("Content-Type"))
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		if !strings.Contains(string(body), `name="file"; filename="hello.bin"`) || !strings.Contains(string(body), "data") {
			t.Errorf("body=%s", body)
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	_, err := New().Upload(context.Background(), srv.URL, MultipartUpload{
		Fields:   map[string]string{"k": "v"},
		FilePath: path,
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
}

// TestBuildMultipartBody_openFail 打不开文件时错误文字与官方一致。
func TestBuildMultipartBody_openFail(t *testing.T) {
	_, _, err := BuildMultipartBody(MultipartUpload{FilePath: "/no/such/file"})
	if err == nil || !strings.Contains(err.Error(), "open file failed：") {
		t.Fatalf("err=%v", err)
	}
}
