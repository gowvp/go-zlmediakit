package httplive

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestParseLive_httpFlv 只认以 .live.flv 结尾的路径，并解析出 RTMP 流标识。
func TestParseLive_httpFlv(t *testing.T) {
	cfg := config.New()
	hs := httpx.New(cfg)
	h := &Handler{cfg: cfg, hs: hs}
	req := httptest.NewRequest("GET", "/live/cam.live.flv?starPts=100", nil)
	r, ok := httpxNewRequest(req)
	if !ok {
		t.Fatal("请求无效")
	}
	info, pts, ok := h.parseLive(r)
	if !ok || info.App != "live" || info.Stream != "cam" || info.Schema != media.SchemaRTMP || pts != 100 {
		t.Fatalf("parseLive = %+v %d %v", info, pts, ok)
	}
}

// TestParseLive_otherPath 普通静态路径不算直播 FLV。
func TestParseLive_otherPath(t *testing.T) {
	cfg := config.New()
	h := &Handler{cfg: cfg}
	req := httptest.NewRequest("GET", "/live/cam.flv", nil)
	r, _ := httpxNewRequest(req) // 尽力清理：测试构造的请求恒为合法
	if _, _, ok := h.parseLive(r); ok {
		t.Fatal("应识别为非直播路径")
	}
}

// httpxNewRequest 复刻 httpx 核心的请求包装，供单元测试用。
func httpxNewRequest(req *http.Request) (*httpx.Request, bool) {
	return &httpx.Request{
		Request: req,
		Path:    req.URL.Path,
		Query:   httpx.ParseQuery(req.URL.RawQuery),
	}, true
}
