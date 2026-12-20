package httpfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/hls"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestDASHMemory 使用网站目录外的切片，避免误把普通文件读取当成播放会话。
// 允许超长：在同一个客户端会话中切换内存和磁盘来源，保持请求和断言相邻。
func TestDASHMemory(t *testing.T) {
	he := startHLS(t, hlsBaseINI, false)
	out := hls.NewService(he.hls).FMP4Factory()(media.MediaTuple{App: "live", Stream: "s", Vhost: media.DefaultVhost}, media.NewProtocolOption(he.cfg.Snapshot()))
	t.Cleanup(out.Close)
	if !out.AddTrack(h264Track{}) {
		t.Fatal("拒绝了 H264")
	}
	out.AddTrackCompleted()
	for i := range hlsTestFrames {
		dts := uint64(i * hlsFrameStep)
		if i%hlsGOP == 0 {
			for _, nal := range [][]byte{nalSPS, nalPPS, nalIDR} {
				out.InputFrame(h264Frame(nal, dts))
			}
		} else {
			out.InputFrame(h264Frame(nalP, dts))
		}
	}
	disk := he.diskFile(t, "live/s/dash.mpd")
	resp, index := he.get(t, "/live/s/dash.mpd")
	cookie := cookieFrom(resp)
	if resp.StatusCode != 200 || cookie == "" || index != disk || !strings.Contains(index, `type="dynamic"`) {
		t.Fatalf("索引 %d %s", resp.StatusCode, index)
	}
	if err := os.WriteFile(filepath.Join(he.dir, "hls_root/live/s/dash.mpd"), []byte("disk"), 0600); err != nil {
		t.Fatal(err)
	}
	resp, index2 := he.get(t, "/live/s/dash.mpd", "Cookie", cookie, "Range", "bytes=0-4")
	if resp.StatusCode != 200 || index != index2 {
		t.Fatalf("未从内存取 MPD %d %s", resp.StatusCode, index2)
	}
	resp, body := he.get(t, "/live/s/init.mp4", "Cookie", cookie)
	if resp.StatusCode != 200 || body != he.diskFile(t, "live/s/init.mp4") {
		t.Fatalf("初始化片 %d", resp.StatusCode)
	}
	out.Close()
	resp, body = he.get(t, "/live/s/dash.mpd", "Cookie", cookie, "Range", "bytes=0-4")
	if resp.StatusCode != 206 || body != "<?xml" {
		t.Fatalf("关流后没有走磁盘 %d %s", resp.StatusCode, body)
	}
}

// TestDASHCookieScope 验证普通文件授权和其他流的播放凭证均不能替代目标流的播放许可。
func TestDASHCookieScope(t *testing.T) {
	he, hook := startPlayHook(t, `{"code":0}`)
	if _, err := he.cfg.Update(map[string]string{"general.enableVhost": "1"}, nil, filepath.Join(t.TempDir(), "config.ini")); err != nil {
		t.Fatal(err)
	}
	parent := he.resp(t, "/live/s/hls.fmp4.m3u8?vhost=first")
	hook.mu.Lock()
	hook.reply = `{"code":-1,"msg":"denied"}`
	hook.mu.Unlock()
	if parent.StatusCode != 404 || cookieFrom(parent) == "" {
		t.Fatalf("父流授权失败 %d", parent.StatusCode)
	}
	child := he.resp(t, "/live/s/child/dash.mpd?vhost=first", "Cookie", cookieFrom(parent))
	if child.StatusCode != 401 || hook.calls.Load() != 2 {
		t.Errorf("误用父流凭证 %d", child.StatusCode)
	}
	other := he.resp(t, "/live/s/dash.mpd?vhost=other", "Cookie", cookieFrom(parent))
	if other.StatusCode != 401 || hook.calls.Load() != 3 {
		t.Errorf("误用其他虚拟主机凭证 %d", other.StatusCode)
	}
	cookie := he.cookies.AddFor(cookieName, "static", time.Minute, &grant{path: "/live/s/"})
	resp := he.resp(t, "/live/s/dash.mpd", "Cookie", cookieName+"="+cookie.Value())
	if resp.StatusCode != 401 || hook.calls.Load() != 4 {
		t.Fatalf("普通 Cookie 被接受 %d", resp.StatusCode)
	}
}
