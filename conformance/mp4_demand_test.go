package conformance

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestMP4VODDemand 每个协议读取独立文件，防止前一个协议建好的源掩盖按需加载失败。
func TestMP4VODDemand(t *testing.T) {
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestMP4VODDemand", NeedsLocal: true, Mutates: "安装并直接播放三份独立录像", Start: harness.StartOptions{
		ExtraOverlays: []harness.ConfigOverlay{{Section: "protocol", Key: "mp4_save_path", Value: "./fixture"}, {Section: "general", Key: "maxStreamWaitMS", Value: "1000"}},
	}})
	c.Doc("播放地址按需读取", func(srv harness.Server) (any, error) {
		dir := filepath.Join(t.TempDir(), "fixture")
		if err := os.MkdirAll(filepath.Join(dir, "record"), 0755); err != nil {
			return nil, err
		}
		data, err := os.ReadFile(filepath.Join(harness.ModuleRoot(t), "testdata/media/h264_aac_nob.mp4"))
		if err != nil {
			return nil, err
		}
		urls := map[string]string{
			"rtmp": "rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + "/record/rtmp.mp4",
			"rtsp": "rtsp://" + harness.ServerAddr(srv, srv.Ports().RTSP) + "/record/rtsp.mp4",
			"http": srv.HTTPBaseURL() + "/record/http.mp4.live.flv",
		}
		for scheme := range urls {
			if err = os.WriteFile(filepath.Join(dir, "record", scheme+".mp4"), data, 0644); err != nil {
				return nil, err
			}
		}
		if err = harness.InstallFixture(t.Context(), srv, dir); err != nil {
			return nil, err
		}
		out := map[string]any{}
		for _, scheme := range []string{"rtmp", "rtsp", "http"} {
			if err = vodDecode(t.Context(), scheme, urls[scheme]); err != nil {
				return nil, fmt.Errorf("按需点播 %w", err)
			}
			out[scheme] = []string{"video", "audio"}
		}
		return out, nil
	})
}
