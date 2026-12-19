package cluster

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/proxy"
)

// TestTemplate 确保非模板百分号和参数里的逗号原样保留，占位符只替换原串中的前两个。
func TestTemplate(t *testing.T) {
	info := media.MediaInfo{MediaTuple: media.MediaTuple{Vhost: "v", App: "test", Stream: "live", Params: "token=1"}}
	for raw, want := range map[string]string{
		"http://a/%s/hls.m3u8?k=a,b": "http://a/test/hls.m3u8?k=a,b&edge=1&vhost=v&token=1",
		"rtsp://a/%s/%s":             "rtsp://a/test/live?edge=1&vhost=v&token=1",
		"rtmp://a/x/y":               "rtmp://a/x/y?edge=1&vhost=v&token=1",
		"http://a/%s/%%/%20/%s":      "http://a/test/%/%20/live?edge=1&vhost=v&token=1",
	} {
		if got := originURL(raw, info); got != want {
			t.Errorf("%s 得到 %s", raw, got)
		}
	}
}

// TestConcurrentMiss 用并发缺流事件确认每个配置快照只切一次地址，已有代理不应拒绝等流者。
func TestConcurrentMiss(t *testing.T) {
	cfg := config.New()
	path := filepath.Join(t.TempDir(), "config.ini")
	if err := os.WriteFile(path, []byte("[cluster]\norigin_url= ; rtsp://a/%s/%s ; ; rtsp://b/%s/%s;\ntimeout_sec=0.4\nretry_count=-1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if ok, err := cfg.Load(path); err != nil || !ok {
		t.Fatalf("配置加载 %v %v", ok, err)
	}
	reg := media.NewRegistry(nil)
	calls := make(chan proxy.Options, 8)
	stop := Bind(reg, cfg, func(opt proxy.Options, force bool) (string, error) {
		if force {
			t.Error("不能强制覆盖现有代理")
		}
		calls <- opt
		return "", proxy.ErrStreamExists
	})
	var wg sync.WaitGroup
	for range cap(calls) {
		wg.Go(func() { reg.NotFound.Emit(media.NotFoundEvent{Reject: func() { t.Error("已有代理被拒绝") }}) })
	}
	wg.Wait()
	stop()
	counts := map[string]int{}
	for range cap(calls) {
		select {
		case opt := <-calls:
			counts[opt.URL]++
			if opt.Timeout != 200*time.Millisecond || opt.RetryCount != -1 || opt.Protocol.EnableMP4 {
				t.Fatalf("参数错误 %+v", opt)
			}
		case <-time.After(time.Second):
			t.Fatal("未收到缺流事件")
		}
	}
	if counts["rtsp://a//?edge=1&vhost=&"] != 4 || len(counts) != 2 {
		t.Fatal(counts)
	}
}
