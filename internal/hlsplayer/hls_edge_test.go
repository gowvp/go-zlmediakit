package hlsplayer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/httpclient"
)

// TestHLSPuller_skip404 切片 404 时跳过，直到成功切片仍继续。
func TestHLSPuller_skip404(t *testing.T) {
	var ok atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/m.m3u8":
			if _, err := w.Write([]byte("#EXTM3U\n#EXTINF:1,\n/miss.ts\n#EXTINF:1,\n/ok.ts\n#EXT-X-ENDLIST\n")); err != nil {
				t.Error(err)
			}
		case "/miss.ts":
			http.NotFound(w, r)
		case "/ok.ts":
			ok.Store(true)
			if _, err := w.Write([]byte{0x47}); err != nil {
				t.Error(err)
			}
		}
	}))
	t.Cleanup(srv.Close)
	p := NewHLSPuller(srv.URL+"/m.m3u8", httpclient.New())
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := p.Run(ctx, &proxySink{}); err != nil {
		t.Fatal(err)
	}
	if !ok.Load() {
		t.Fatal("没有请求成功切片")
	}
}

// TestHTTPPuller_badStatus 非 200 时报错。
func TestHTTPPuller_badStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(srv.Close)
	err := NewHTTPPuller(srv.URL, httpclient.New()).Run(context.Background(), &proxySink{})
	if err == nil || err.Error() != "bad http status code:403" {
		t.Fatalf("err=%v", err)
	}
}
