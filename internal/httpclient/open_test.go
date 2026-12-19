package httpclient

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestOpen_stream 不把响应体读进内存，可边读边消费。
func TestOpen_stream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := w.Write([]byte("chunk")); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	resp, err := New().Open(context.Background(), srv.URL, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() // 尽力清理：测试读流
	data, err := io.ReadAll(resp.Body)
	if err != nil || string(data) != "chunk" || resp.Status != http.StatusOK {
		t.Fatalf("data=%q status=%d err=%v", data, resp.Status, err)
	}
}
