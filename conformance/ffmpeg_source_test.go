package conformance

import (
	"crypto/md5"
	"fmt"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// ffmpegSourceRules 过滤 HTTP 响应中日期与鉴权失败时随机生成的 Cookie 头。
func ffmpegSourceRules() []harness.Rule {
	return optionalRules(append(apiCommonRules(), wrongSecretRules()...))
}

// TestFFmpegSource_args 覆盖 addFFmpegSource、delFFmpegSource、listFFmpegSource 的参数校验与错误分支。
func TestFFmpegSource_args(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestFFmpegSource_args"})
	rules := ffmpegSourceRules()

	c.Note("addFFmpegSource 不带任何参数")
	c.HTTP(harness.API("addFFmpegSource"), rules...)

	c.Note("addFFmpegSource 只带 src_url")
	c.HTTP(harness.API("addFFmpegSource", "src_url", "/no/such.mp4"), rules...)

	c.Note("addFFmpegSource 缺 timeout_ms")
	c.HTTP(harness.API("addFFmpegSource", "src_url", "/no/such.mp4", "dst_url", "rtmp://127.0.0.1/live/review_ff"), rules...)

	for _, missing := range []string{"src_url", "dst_url"} {
		other := "src_url"
		if missing == other {
			other = "dst_url"
		}
		c.Note("只缺 " + missing)
		c.HTTP(harness.API("addFFmpegSource", other, "a", "timeout_ms", "100"), rules...)
	}
	c.Note("delFFmpegSource 不带 key")
	c.HTTP(harness.API("delFFmpegSource"), rules...)

	c.Note("delFFmpegSource key 为空串")
	c.HTTP(harness.API("delFFmpegSource", "key", ""), rules...)

	c.Note("delFFmpegSource key 不存在")
	c.HTTP(harness.API("delFFmpegSource", "key", "nokey"), rules...)

	c.Note("listFFmpegSource 空列表")
	c.HTTP(harness.API("listFFmpegSource"), rules...)

	for _, name := range []string{"addFFmpegSource", "delFFmpegSource", "listFFmpegSource"} {
		c.Note(name + " 缺少 secret")
		c.HTTP(harness.Request{Method: "GET", Target: "/index/api/" + name + "?src_url=a&dst_url=b&timeout_ms=1&key=k"}, rules...)
		c.Note(name + " 错误 secret")
		c.HTTP(harness.Request{Method: "GET", Target: "/index/api/" + name + "?secret=bad&src_url=a&dst_url=b&timeout_ms=1&key=k"}, rules...)
	}
}

// TestFFmpegSource_run 覆盖添加失败的几种真实路径：目的地协议不支持、本机目的地 ffmpeg 退出、非本机目的地 ffmpeg 退出、timeout_ms 非数字。
func TestFFmpegSource_run(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestFFmpegSource_run", Start: harness.StartOptions{ExtraOverlays: harness.FFmpegOverlays(t)}})
	rules := ffmpegSourceRules()

	c.Note("目的地是 http，本机")
	c.HTTP(harness.API("addFFmpegSource", "src_url", "/no/such.mp4", "dst_url", "http://127.0.0.1/live/review_ff0", "timeout_ms", "1000"), rules...)

	c.Note("目的地是本机 rtmp，源不存在")
	c.HTTP(harness.API("addFFmpegSource", "src_url", "/no/such.mp4", "dst_url", "rtmp://127.0.0.1/live/review_ff1", "timeout_ms", "1000"), rules...)

	c.Note("目的地是非本机 rtmp，源不存在")
	c.HTTP(harness.API("addFFmpegSource", "src_url", "/no/such.mp4", "dst_url", "rtmp://192.0.2.1/live/review_ff2", "timeout_ms", "1000"), rules...)

	c.Note("timeout_ms 非数字")
	c.HTTP(harness.API("addFFmpegSource", "src_url", "/no/such.mp4", "dst_url", "rtmp://127.0.0.1/live/review_ff3", "timeout_ms", "abc"), rules...)

	c.Note("timeout_ms 为负数")
	c.HTTP(harness.API("addFFmpegSource", "src_url", "/no/such.mp4", "dst_url", "rtmp://127.0.0.1/live/review_ff4", "timeout_ms", "-1"), rules...)

	c.Note("ffmpeg_cmd_key 指向不存在的键")
	c.HTTP(harness.API("addFFmpegSource", "src_url", "/no/such.mp4", "dst_url", "rtmp://127.0.0.1/live/review_ff5", "timeout_ms", "1000", "ffmpeg_cmd_key", "ffmpeg.not_exist"), rules...)

	c.Note("失败之后 list 还应该是空的")
	c.HTTP(harness.API("listFFmpegSource"), rules...)
}

// 测试用远端保留地址不接收网络连接，真实 ffmpeg 把合成视频写到空输出。
const (
	remoteSourceDst = "rtmp://192.0.2.1/live/ffmpeg"
	streamInput     = "color=size=16x16:rate=1"
	streamTemplate  = `%s -re -f lavfi -i "%s" -metadata title="one two" -f null -`
)

// TestFFmpegSource_lifecycle 用带空格的参数和省略目的地址的模板启动真实进程，列表必须保留完整命令和首个来源。
func TestFFmpegSource_lifecycle(t *testing.T) {
	overlays := harness.FFmpegOverlays(t)
	bin := "/usr/bin/ffmpeg"
	if len(overlays) > 0 {
		bin = overlays[0].Value
	}
	overlays = append(overlays, harness.ConfigOverlay{Section: "ffmpeg", Key: "stream", Value: streamTemplate})
	c := harness.NewCase(t, harness.CaseOptions{Start: harness.StartOptions{ExtraOverlays: overlays}, Mutates: "添加并删除 FFmpeg 拉流任务"})
	c.SetVar("ffmpeg_bin", bin)
	rules := ffmpegSourceRules()
	for _, src := range []string{streamInput, "other"} {
		c.HTTP(harness.API("addFFmpegSource", "src_url", src, "dst_url", remoteSourceDst, "timeout_ms", "500abc", "ffmpeg_cmd_key", "ffmpeg.stream"), rules...)
	}
	listRules := append(rules,
		harness.Rule{In: harness.InBody, Path: "data[0].cmd", Equals: fmt.Sprintf(streamTemplate, "{{ffmpeg_bin}}", streamInput), Reason: "两端 ffmpeg 安装路径不同，完整命令必须和各自配置一致"},
		harness.Rule{In: harness.InHeader("Content-Length"), Shape: "[0-9]+", Tag: "content_length", Reason: "安装路径长度随系统变化，HTTP 客户端按实际字节数取包"})
	for range 2 {
		c.HTTP(harness.API("listFFmpegSource"), listRules...)
	}
	key := fmt.Sprintf("%x", md5.Sum([]byte(remoteSourceDst)))
	for range 2 {
		c.HTTP(harness.API("delFFmpegSource", "key", key), rules...)
	}
	c.HTTP(harness.API("listFFmpegSource"), rules...)
}

// TestFFmpegSource_options 对比本机协议和模板解析，版本命令会正常退出，不能误报缺少文件。
func TestFFmpegSource_options(t *testing.T) {
	overlays := append(harness.FFmpegOverlays(t),
		harness.ConfigOverlay{Section: "ffmpeg", Key: "version", Value: "%s -version"},
		harness.ConfigOverlay{Section: "ffmpeg", Key: "bad", Value: "bad %s"})
	c := harness.NewCase(t, harness.CaseOptions{Start: harness.StartOptions{ExtraOverlays: overlays}, Mutates: "尝试启动 FFmpeg 并检查失败后清表"})
	rules := ffmpegSourceRules()
	for _, test := range []struct{ scheme, ms, key string }{
		{"rtmps", "500", "version"}, {"rtsps", "500", "version"}, {"rtmp", "500", "bad"}, {"rtsp", "600abc", "version"},
		{"rtmp", "0", "version"}, {"rtmp", "9999999999999999999999", "version"},
	} {
		c.HTTP(harness.API("addFFmpegSource", "src_url", "中文 +%", "dst_url", test.scheme+"://127.0.0.1/live/ffmpeg", "timeout_ms", test.ms, "ffmpeg_cmd_key", "ffmpeg."+test.key), rules...)
	}
	c.HTTP(harness.API("delFFmpegSource", "key", strings.Repeat("a", 512)), rules...)
	c.HTTP(harness.API("listFFmpegSource"), rules...)
}

// TestFFmpegSource_missingBin 区分可执行文件缺失和输入文件缺失，校验启动失败的退出值。
func TestFFmpegSource_missingBin(t *testing.T) {
	opt := harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{{Section: "ffmpeg", Key: "bin", Value: "/no/ffmpeg_zlm_10"}}}
	c := harness.NewCase(t, harness.CaseOptions{Start: opt, Mutates: "验证程序不存在时清表"})
	c.HTTP(harness.API("addFFmpegSource", "src_url", "x", "dst_url", remoteSourceDst, "timeout_ms", "500"), ffmpegSourceRules()...)
	c.HTTP(harness.API("listFFmpegSource"), ffmpegSourceRules()...)
}
