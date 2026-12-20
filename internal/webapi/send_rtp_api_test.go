package webapi

import (
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmpmedia"
	"github.com/gowvp/go-zlmediakit/internal/vod"
)

// TestSendRtpAPIValidation 流不存在和缺参时的响应与官方一致。
func TestSendRtpAPIValidation(t *testing.T) {
	e := startAPI(t, "", nil)
	sec := "secret=" + testSecret
	for _, p := range []struct {
		path string
		want float64
		msg  string
	}{
		{"/index/api/startSendRtp?" + sec + "&vhost=__defaultVhost__&app=live&stream=x&ssrc=1&dst_url=127.0.0.1&dst_port=1&is_udp=1", -500, msgSourceStreamNotFound},
		{"/index/api/stopSendRtp?" + sec + "&vhost=__defaultVhost__&app=live&stream=x", -500, msgStreamNotFound},
		{"/index/api/listRtpSender?" + sec + "&vhost=__defaultVhost__&app=live&stream=x", -500, msgSourceStreamNotFound},
	} {
		m := e.apiJSON(t, p.path)
		if m["code"] != p.want || m["msg"] != p.msg {
			t.Fatalf("%s => %#v", p.path, m)
		}
	}
	m := e.apiJSON(t, "/index/api/startSendRtp?"+sec+"&vhost=__defaultVhost__&app=live&stream=x")
	if m["code"] != float64(codeInvalidArgs) {
		t.Fatalf("缺参: %v", m)
	}
}

// TestSendRtpVOD 用真实录像和发布表验证虚拟主机隔离、并发登记和不允许起流的接口。
func TestSendRtpVOD(t *testing.T) {
	var reg *media.Registry
	e := startAPI(t, "[general]\nenableVhost=1\n", func(o *Options) {
		reg = media.NewRegistry(func() media.RegistryConfig { return media.RegistryConfigFrom(o.Config.Snapshot()) })
		o.Media = reg
		streams := rtmpmedia.NewServiceRegistry(func() rtmpmedia.Config { return rtmpmedia.ConfigFrom(o.Config.Snapshot()) }, rtmpmedia.Services{Media: reg})
		reg.LoadVOD = vod.Demand(t.Context(), o.Config, streams, o.ExeDir)
	})
	root := filepath.Join(e.dir, "mp4_root")
	senderRecording(t, filepath.Join(root, "site", "record"))
	const query = "?vhost=site&app=record&stream=clip.mp4&from_mp4=1"
	for _, api := range []string{"listRtpSender", "stopSendRtp"} {
		if got := e.apiJSON(t, "/index/api/"+api+query); got["code"] != float64(codeNotFound) {
			t.Fatalf("%s 意外加载录像 %v", api, got)
		}
	}
	t.Run("isolation", func(t *testing.T) { senderVODIsolation(t, e, root) })
	t.Run("concurrent", func(t *testing.T) {
		for range 4 {
			t.Run("talk", func(t *testing.T) {
				t.Parallel()
				got := e.apiJSON(t, "/index/api/startSendRtpTalk"+query+"&ssrc=1&recv_stream_id=absent")
				if got["msg"] != "can not find the target stream" {
					t.Errorf("没有复用同名点播 %v", got)
				}
			})
		}
	})
	if got := reg.List(media.SchemaRTMP, "site", "record", "clip.mp4"); len(got) != 1 || got[0].OriginType() != media.OriginMP4VOD {
		t.Fatalf("点播源登记异常 %v", got)
	}
}

// senderRecording 在测试的私有目录放置一段真实可读的文件，防止误把文件不存在当成路径保护。
func senderRecording(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("../../testdata/media/h264_aac_nob.mp4")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "clip.mp4"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

// senderVODIsolation 尝试从虚拟主机、应用和文件三个位置访问另一路录像，链接只指向测试目录。
func senderVODIsolation(t *testing.T, e *testEnv, root string) {
	assertMissing := func(vhost, stream string) {
		t.Helper()
		q := url.Values{"vhost": {vhost}, "app": {"record"}, "stream": {stream}, "ssrc": {"1"}, "recv_stream_id": {"absent"}, "from_mp4": {"1"}}
		if got := e.apiJSON(t, "/index/api/startSendRtpTalk?"+q.Encode()); got["code"] != float64(codeNotFound) {
			t.Errorf("访问了其他目录 %s/%s %v", vhost, stream, got)
		}
	}
	senderRecording(t, filepath.Join(root, "other", "record"))
	assertMissing("other/../site", "clip.mp4")
	assertMissing("site", "../../other/record/clip.mp4")
	if err := os.MkdirAll(filepath.Join(root, "alias"), 0755); err != nil {
		t.Fatal(err)
	}
	for path, target := range map[string]string{
		"linked":                "site",
		"alias/record":          "../site/record",
		"other/record/link.mp4": "../../site/record/clip.mp4",
	} {
		if err := os.Symlink(filepath.FromSlash(target), filepath.Join(root, path)); err != nil {
			t.Skipf("当前环境无法创建链接 %v", err)
		}
	}
	assertMissing("linked", "clip.mp4")
	assertMissing("alias", "clip.mp4")
	assertMissing("other", "link.mp4")
}
