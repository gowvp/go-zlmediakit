package app

import (
	"path/filepath"
	"testing"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/proxy"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/rtmpmedia"
)

// TestProxyReplayReload 验证存量代理断线时采用热更新后的策略，等待期间再改回默认值也能重建。
func TestProxyReplayReload(t *testing.T) {
	cfg, dir := config.New(), t.TempDir()
	reg := rtmpmedia.NewServiceRegistry(func() rtmpmedia.Config { return rtmpmedia.ConfigFrom(cfg.Snapshot()) }, rtmpmedia.Services{Media: media.NewRegistry(nil)})
	opt := proxy.Options{MediaTuple: media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: "reload"}, Protocol: media.NewProtocolOption(cfg.Snapshot()), URL: "rtsp://example.test/live/camera"}
	out, err := openProxyOutput(reg, cfg, opt, "rtsp", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Stop(0)
	if err := out.SetMetaData(rtmp.Object{"videocodecid": 7.0}); err != nil {
		t.Fatal(err)
	}
	for _, payload := range [][]byte{w.H264Config(), w.H264Key(), w.H264Inter()} {
		if err := out.WritePacket(w.TypeVideo, 0, payload); err != nil {
			t.Fatal(err)
		}
	}
	if out.Source() == nil || out.Detach() {
		t.Fatal("默认配置必须重建")
	}
	for _, value := range []string{"0", "1"} {
		if n, err := cfg.Update(map[string]string{resetWhenRePlay: value}, nil, filepath.Join(dir, "config.ini")); err != nil || n != 1 {
			t.Fatal(n, err)
		}
		if value == "0" && !out.Detach() {
			t.Fatal("存量代理没有按热更新保留输出")
		}
		opt.Replay = out
		next, err := openProxyOutput(reg, cfg, opt, "rtsp", nil)
		if err != nil {
			t.Fatal(err)
		}
		if (next == out) != (value == "0") {
			t.Fatal("未采用重试时配置", value)
		}
		if next != out {
			next.Stop(0)
		}
	}
}
