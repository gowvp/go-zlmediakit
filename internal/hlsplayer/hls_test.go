package hlsplayer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/httpclient"
	"github.com/gowvp/go-zlmediakit/internal/proxy"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// TestHLSPuller_vod 点播 m3u8：下载两个官方样例 TS 并输出视频包。
func TestHLSPuller_vod(t *testing.T) {
	seg0, err := os.ReadFile(filepath.Join("..", "hls", "testdata", "oracle_h264_seg0.ts"))
	if err != nil {
		t.Fatal(err)
	}
	seg1, err := os.ReadFile(filepath.Join("..", "hls", "testdata", "oracle_h264_seg1.ts"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/live.m3u8":
			if _, err := w.Write([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:3\n#EXTINF:2,\n/seg0.ts\n#EXTINF:2,\n/seg1.ts\n#EXT-X-ENDLIST\n")); err != nil {
				t.Error(err)
			}
		case "/seg0.ts":
			if _, err := w.Write(seg0); err != nil {
				t.Error(err)
			}
		case "/seg1.ts":
			if _, err := w.Write(seg1); err != nil {
				t.Error(err)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	sink := &proxySink{}
	p := NewHLSPuller(srv.URL+"/live.m3u8", httpclient.New())
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := p.Run(ctx, sink); err != nil {
		t.Fatalf("run: %v", err)
	}
	if sink.videos() < 1 {
		t.Fatalf("期望至少 1 个视频包，得到 %d", sink.videos())
	}
}

type proxySink struct {
	mu  sync.Mutex
	n   int
	err error
}

// SetMetaData 忽略元数据。
func (s *proxySink) SetMetaData(any) error { return nil }

// Close 模拟关闭。
func (s *proxySink) Close() error { return nil }

// WritePacket 统计视频包。
func (s *proxySink) WritePacket(typ uint8, _ uint32, _ []byte) error {
	if typ == rtmp.TypeVideo {
		s.mu.Lock()
		s.n++
		s.mu.Unlock()
	}
	return s.err
}

// videos 获取已写入视频包总数。
func (s *proxySink) videos() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n
}

var _ proxy.Puller = (*HLSPuller)(nil)
