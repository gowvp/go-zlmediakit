package webapi

import (
	"github.com/gowvp/go-zlmediakit/internal/media"
	"strings"
	"testing"
)

func TestTrafficStatsSecretAndRetention(t *testing.T) {
	var reg *media.Registry
	env := startAPI(t, "", func(o *Options) { reg = media.NewRegistry(nil); o.Media = reg })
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
