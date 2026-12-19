package hlsplayer

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/httpclient"
)

// TestFetchIndex_badHTTP 索引非 200 时报错。
func TestFetchIndex_badHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	p := NewHLSPuller(srv.URL+"/m.m3u8", httpclient.New())
	p.playURL = p.URL
	err := p.fetchIndex(t.Context())
	if err == nil || err.Error() != "bad http status code:500" {
		t.Fatalf("err=%v", err)
	}
}

// TestParseM3U8_resolveRelative 相对路径合成。
func TestParseM3U8_resolveRelative(t *testing.T) {
	pl, err := ParseM3U8("http://host/dir/index.m3u8", "#EXTM3U\n#EXTINF:1,\n../seg.ts\n")
	if err != nil || pl.Segments[0].URL != "http://host/seg.ts" {
		t.Fatalf("seg=%v err=%v", pl.Segments, err)
	}
}

// TestTSToSink_reset 不 panic。
func TestTSToSink_reset(t *testing.T) {
	newTSToSink(&proxySink{}).reset()
}

// TestFetchIndex_badM3U8 正文不是 m3u8 时失败。
func TestFetchIndex_badM3U8(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := w.Write([]byte("text")); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	p := NewHLSPuller(srv.URL+"/m.m3u8", httpclient.New())
	err := p.fetchIndex(t.Context())
	if err != errNotM3U8 {
		t.Fatalf("err=%v", err)
	}
}

// TestVariantSelection 故意让最高码率出现在第一行，验证实际访问的子地址和重复片段去重。
func TestVariantSelection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		list := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=900\nhi.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=100\nlo.m3u8\n"
		switch r.URL.Path {
		case "/hi.m3u8":
			list = "#EXTM3U\n#EXTINF:1,\na.ts\n#EXTINF:1,\na.ts\n#EXT-X-ENDLIST\n"
		case "/lo.m3u8":
			http.NotFound(w, r)
			return
		}
		if _, err := w.Write([]byte(list)); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	p := NewHLSPuller(srv.URL, nil)
	if err := p.fetchIndex(t.Context()); err != nil || len(p.segQueue) != 1 || p.segQueue[0].URL != srv.URL+"/a.ts" {
		t.Fatalf("切片 %v 错误 %v", p.segQueue, err)
	}
}

// TestBadPlaylistNumbers 拒绝无法转换为安全时间或序列号的外部数值。
func TestBadPlaylistNumbers(t *testing.T) {
	for _, line := range []string{"#EXTINF:NaN,", "#EXTINF:1e30,", "#EXT-X-TARGETDURATION:-1", "#EXT-X-MEDIA-SEQUENCE:bad"} {
		if _, err := ParseM3U8("http://host/index.m3u8", "#EXTM3U\n"+line+"\nvideo.ts\n"); err == nil {
			t.Fatalf("没有拒绝 %q", line)
		}
	}
}
