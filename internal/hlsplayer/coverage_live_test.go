package hlsplayer

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// TestHLSPuller_livePoll 直播首轮成功后让索引短暂失败，再返回结束标记验证重试、重复片段过滤和退出。
func TestHLSPuller_livePoll(t *testing.T) {
	var n, hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/s.ts" {
			hits.Add(1)
			http.NotFound(w, r)
			return
		}
		list := "#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXT-X-MEDIA-SEQUENCE:1\n#EXTINF:0.1,\n/s.ts\n"
		switch n.Add(1) {
		case 2:
			w.WriteHeader(http.StatusInternalServerError)
			return
		case 3:
			list += "#EXT-X-ENDLIST\n"
		}
		if _, err := w.Write([]byte(list)); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	p := NewHLSPuller(srv.URL+"/live.m3u8", nil)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	if err := p.Run(ctx, &proxySink{}); err != nil || n.Load() != 3 || hits.Load() != 1 {
		t.Fatalf("索引 %d 切片 %d 错误 %v", n.Load(), hits.Load(), err)
	}
}

// TestHLSPuller_delay 分别验证首次序号为零、重复列表和点播的刷新公式。
func TestHLSPuller_delay(t *testing.T) {
	var vod atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		list := "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:4,\n/s.ts\n"
		if vod.Load() {
			list += "#EXT-X-ENDLIST\n"
		}
		if _, err := w.Write([]byte(list)); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	p := NewHLSPuller(srv.URL, nil)
	for i, want := range []float64{6, 3, 2} {
		vod.Store(i == 2)
		if err := p.fetchIndex(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := p.playlistDelay(); got != want {
			t.Fatalf("第 %d 轮刷新间隔 %v，希望 %v", i, got, want)
		}
	}
}

// TestHLSPuller_failurePacing 用真实超时和 404 先后触发超时倍数的两个方向，并检查失败后仍有节流。
func TestHLSPuller_failurePacing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			<-r.Context().Done()
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	p := NewHLSPuller(srv.URL, nil)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	dec := newTSToSink(&proxySink{})
	if _, err := p.fetchSegment(ctx, dec, Segment{URL: srv.URL + "/slow", Duration: 0.05}); err != nil || p.timeoutMultiple != 3 {
		t.Fatalf("超时倍数 %d 错误 %v", p.timeoutMultiple, err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := p.fetchSegment(ctx, dec, Segment{URL: srv.URL + "/missing", Duration: 4}); !errors.Is(err, context.DeadlineExceeded) || p.timeoutMultiple != 2 {
		t.Fatalf("404 后倍数 %d 节流 %v", p.timeoutMultiple, err)
	}
}
