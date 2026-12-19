package hlsplayer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/httpclient"
)

// TestHTTPPuller_stream 持续 HTTP-TS 流解复用出视频包。
func TestHTTPPuller_stream(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "hls", "testdata", "oracle_h264_seg0.ts"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := w.Write(data); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	sink := &proxySink{}
	p := NewHTTPPuller(srv.URL, httpclient.New())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.Run(ctx, sink); err != nil {
		t.Fatal(err)
	}
	if sink.videos() < 1 {
		t.Fatal("没有解出视频包")
	}
}
