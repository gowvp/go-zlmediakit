package conformance

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// 文件放在自定义录像根目录下，检索和播放共用同一个实际样本。
	vodDir   = "fixture/record/live/flv41/2026-12-19/"
	vodTuple = "&vhost=__defaultVhost__&app=live&stream=flv41"
	vodBase  = "/index/api/"
)

// vodFixture 把正常、空和截断的文件放进被测进程的私有目录，避免使用宿主的绝对路径。
func vodFixture(t *testing.T, srv harness.Server) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, vodDir), 0755); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(harness.ModuleRoot(t), "testdata/media/h264_aac_nob.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{vodDir + "clip.mp4": b, "fixture/bad.mp4": b[:48], "fixture/empty.mp4": nil} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := harness.InstallFixture(t.Context(), srv, filepath.Join(dir, "fixture")); err != nil {
		t.Fatal(err)
	}
}

// TestMP4VODRequired 每个参数各缺一次，验证鉴权顺序和必填参数的文字与标点。
func TestMP4VODRequired(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestMP4VODRequired"})
	for _, item := range []struct{ name, extra string }{
		{"getMP4RecordFile", ""}, {"loadMP4File", "&file_path=absent.mp4"}, {"seekRecordStamp", "&schema=rtmp&stamp=100"}, {"setRecordSpeed", "&schema=rtmp&speed=2"},
	} {
		path := vodBase + item.name
		full := vodTuple + item.extra
		for _, query := range []string{"", "?secret=wrong" + full, "?secret={{secret}}" + full} {
			c.HTTP(recordGet(path+query), vodRules()...)
		}
		for _, pair := range strings.Split(full, "&")[1:] {
			c.HTTP(recordGet(path+"?secret={{secret}}"+strings.Replace(full, "&"+pair, "", 1)), vodRules()...)
		}
	}
}

// vodRules 两个进程的工作目录不同，只替换 record 之前的绝对路径和随之变化的响应长度。
func vodRules() []harness.Rule {
	rule := recordPathRule()
	rule.Regex = `"rootPath" : "([^"]*?)record/`
	return append(snapParamsRules(), rule, ignoredNumberBodyLengthRule("录像目录长度随工作目录变化"))
}

// TestMP4VOD 从同一文件验证加载、重名、控制和实际播放，加载成功后才允许进入播放阶段。
func TestMP4VOD(t *testing.T) {
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestMP4VOD", NeedsLocal: true, Mutates: "复制录像并加载 live/flv41"})
	c.Doc("准备录像", func(srv harness.Server) (any, error) { vodFixture(t, srv); return true, nil })
	for _, p := range []string{"2026-12", "2026-12-19", "2030-01-01"} {
		c.HTTP(recordGet(vodBase+"getMP4RecordFile?secret={{secret}}"+vodTuple+"&customized_path=fixture&period="+p), vodRules()...)
	}
	for _, path := range []string{"fixture/empty.mp4", "fixture/bad.mp4", vodDir + "clip.mp4", vodDir + "clip.mp4"} {
		c.HTTP(recordGet(vodBase+"loadMP4File?secret={{secret}}"+vodTuple+"&enable_hls=0&file_repeat=1&file_path="+path), snapParamsRules()...)
	}
	c.Doc("点播来源与轨道", func(srv harness.Server) (any, error) {
		var m map[string]any
		shellWaitFor(t, "点播双轨", func() bool {
			m = shellAPI(t, srv, "getMediaInfo", "schema", "rtmp", "vhost", "__defaultVhost__", "app", "live", "stream", "flv41")
			tracks, ok := m["tracks"].([]any)
			return ok && len(tracks) == 2
		})
		return m["originTypeStr"], nil
	})
	for _, q := range []string{"seekRecordStamp?stamp=99999", "seekRecordStamp?stamp=0", "setRecordSpeed?speed=0", "setRecordSpeed?speed=2", "setRecordSpeed?speed=1"} {
		c.HTTP(recordGet(vodBase+q+"&secret={{secret}}&schema=rtmp"+vodTuple), snapParamsRules()...)
	}
	c.Doc("回环时四个入口解码", func(srv harness.Server) (any, error) { return vodPlay(t, srv) })
}

// vodPlay 连续读取超过两秒的样本周期，确认回环后新连接也能拿到可解码的双轨数据。
func vodPlay(t *testing.T, srv harness.Server) (any, error) {
	out := map[string]any{}
	for _, scheme := range []string{"rtmp", "rtsp"} {
		port := srv.Ports().RTMP
		if scheme == "rtsp" {
			port = srv.Ports().RTSP
		}
		raw := scheme + "://" + harness.ServerAddr(srv, port) + "/live/flv41"
		if err := vodDecode(t.Context(), scheme, raw); err != nil {
			return nil, err
		}
		out[scheme] = []string{"video", "audio"}
	}
	for _, scheme := range []string{"http", "ws"} {
		b, err := liveSample(t.Context(), srv, scheme, "flv", flvClip)
		if err != nil {
			return nil, err
		}
		tracks, err := flvProbe(t, b)
		if err != nil {
			return nil, err
		}
		out[scheme] = tracks
	}
	return out, nil
}

// vodDecode 只比较解码出的音视频，连接时机不同会改变首帧时间戳和交织顺序。
func vodDecode(parent context.Context, scheme, raw string) error {
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()
	args := []string{"-v", "error", "-analyzeduration", "500000", "-read_intervals", "%+1.2", "-show_entries", "frame=media_type,width,height", "-of", "csv=p=0"}
	if scheme == "rtsp" {
		args = append(args, "-rtsp_transport", "tcp")
	}
	b, err := exec.CommandContext(ctx, "ffprobe", append(args, raw)...).CombinedOutput()
	if err != nil || !strings.Contains(string(b), "video,320,240") || !strings.Contains(string(b), "audio") {
		return fmt.Errorf("%s 解码失败 %v: %s", scheme, err, b)
	}
	return nil
}
