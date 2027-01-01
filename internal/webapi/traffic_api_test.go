package webapi

import (
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestTrafficStatsSecretAndRetention 验证新接口沿用鉴权并保留已结束短会话。
func TestTrafficStatsSecretAndRetention(t *testing.T) {
	var reg *media.Registry
	env := startAPI(t, "", func(o *Options) { reg = media.NewRegistry(nil); reg.Traffic.Enable(); o.Media = reg })
	c := reg.OpenTraffic(media.MediaInfo{MediaTuple: media.MediaTuple{Vhost: "__defaultVhost__", App: "a", Stream: "private"}})
	c.In(44)
	c.Close()
	_, body := env.do(t, "/index/api/getTrafficStats")
	if strings.Contains(body, "private") {
		t.Fatal("unauthenticated stream metadata", body)
	}
	got := env.apiJSON(t, "/index/api/getTrafficStats")
	rows := got["data"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["inboundBytes"] != float64(44) || got["epoch"] == "" {
		t.Fatalf("%v", got)
	}
}
