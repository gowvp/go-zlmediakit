package conformance

import (
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/mediahost"
)

const (
	// snapLongQueryLen 是超长地址用例里查询串的长度：远超命令行缓冲区（2048 字节），一定会被截断。
	snapLongQueryLen = 3000
	// snapCmdBufferLimit 是命令行展开后的最大长度：官方版用 2048 字节的缓冲区，留一个结束符，最多 2047 个字节。
	snapCmdBufferLimit = 2047
	// snapMissingBin 是不存在的 ffmpeg 路径。
	snapMissingBin = "/nonexistent/ffmpeg"
)

// TestAPI_getSnap_commandLine url 参数会原样展开进 ffmpeg.snap 模板，再按类似 shell 的规则（引号、反斜杠转义、空白分隔）切成参数，
// 所以 url 里带空格和选项会改变 ffmpeg 的参数（这是官方版的行为，owl 的地址不会这样写，但响应必须一致）；
// 引号不配对时子进程直接失败，回默认截图；没有 shell，所以 $、&、;、| 都只是普通字符；
// 展开后超过 2047 字节的命令行被截断，ffmpeg 拿到残缺的参数，同样失败。
func TestAPI_getSnap_commandLine(t *testing.T) {
	r := newSnapRig(t, "TestAPI_getSnap_commandLine")
	long := "{base}/ok.mp4?" + strings.Repeat("A", snapLongQueryLen)
	for label, tmpl := range map[string]string{
		"scale": "{base}/ok.mp4 -vf scale=320:180", "quoted": `"{base}/ok.mp4" -vf scale=160:90`,
		"single": `'{base}/ok.mp4'`, "unbalanced": `"{base}/ok.mp4`, "meta": "{base}/ok.mp4?a=1&b=$(id);c",
		"escape": `{base}/ok.mp4?v=\x41\102`, "chinese": "{base}/ok.mp4?名=中文", "plus": "{base}/ok.mp4 -vf scale=80:45", "long": long,
	} {
		r.label(label, tmpl)
	}
	r.observe("多出来的 -vf 参数生效", snapCall{url: "{base}/ok.mp4 -vf scale=320:180"})
	r.observe("双引号包住地址", snapCall{url: `"{base}/ok.mp4" -vf scale=160:90`})
	r.observe("单引号包住地址", snapCall{url: `'{base}/ok.mp4'`})
	r.observe("引号不配对", snapCall{url: `"{base}/ok.mp4`})
	r.observe("shell 特殊字符不被解释", snapCall{url: "{base}/ok.mp4?a=1&b=$(id);c"})
	r.observe("反斜杠转义（十六进制和八进制）", snapCall{url: `{base}/ok.mp4?v=\x41\102`})
	r.observe("地址里有中文", snapCall{url: "{base}/ok.mp4?名=中文"})
	r.observe("查询串里的加号表示空格", snapCall{url: "{base}/ok.mp4 -vf scale=80:45", plusEncoded: true})
	r.c.Doc("来源收到的查询串", func(harness.Server) (any, error) {
		return map[string]any{"distinct": snapDistinctQueries(r.host.Queries(mediahost.PathOK))}, nil
	})
	r.observe("超长地址被截断后失败", snapCall{url: long, hideRequested: true})
	r.c.Doc("超长命令行的日志头", func(srv harness.Server) (any, error) { return snapLongLogDoc(r, srv) })
	r.observeTree("目录", snapRemoteRoot)
}

// snapLongLogDoc 找到超长地址那次的 ffmpeg 日志，返回命令行的长度和切出的参数个数：
// 命令行应当正好被截成缓冲区能放下的最大长度，剩下的参数（输出路径）都丢了。
func snapLongLogDoc(r *snapRig, srv harness.Server) (any, error) {
	texts, _, err := snapReadLogTexts(r.t, srv, snapRemoteLogDir)
	if err != nil {
		return nil, err
	}
	marker := strings.Repeat("A", snapLongQueryLen/10)
	for _, content := range texts {
		if !strings.Contains(content, marker) {
			continue
		}
		head, _, _ := strings.Cut(content, snapLogEnd)
		_, afterCmd, _ := strings.Cut(head, "cmd=")
		cmd, _, _ := strings.Cut(afterCmd, " #####\r\n")
		return map[string]any{"cmd_len": len(cmd), "args": strings.Count(head, "\r\narg[") - 1, "truncated": len(cmd) == snapCmdBufferLimit}, nil
	}
	return map[string]any{"found": false}, nil
}

// TestAPI_getSnap_customConfig 配置项生效：ffmpeg.snap 换成带缩放的命令模板、api.snapRoot 换成别的目录、
// ffmpeg.log 换成别的日志路径；截图写进新目录，旧的默认目录不会被创建，日志文件名用新的前缀。
func TestAPI_getSnap_customConfig(t *testing.T) {
	r := newSnapRig(t, "TestAPI_getSnap_customConfig",
		harness.ConfigOverlay{Section: "ffmpeg", Key: "snap", Value: "%s -i %s -y -f mjpeg -frames:v 1 -vf scale=320:180 -an %s"},
		harness.ConfigOverlay{Section: "api", Key: "snapRoot", Value: "./www/mysnap"},
		harness.ConfigOverlay{Section: "ffmpeg", Key: "log", Value: "./ffmpeg/custom.log"})
	r.label("ok", "{base}/ok.mp4")
	r.observe("自定义命令模板截出 320x180", snapCall{url: "{base}/ok.mp4"})
	r.observeTree("自定义截图根目录", "/opt/media/bin/www/mysnap")
	r.observeTree("默认截图根目录没有被创建", snapRemoteRoot)
	r.observeLogs("自定义日志路径", snapRemoteLogDir)
}

// TestAPI_getSnap_logDisabled ffmpeg.log 为空时不写日志文件：截图照常成功，日志目录里没有任何日志。
func TestAPI_getSnap_logDisabled(t *testing.T) {
	r := newSnapRig(t, "TestAPI_getSnap_logDisabled", harness.ConfigOverlay{Section: "ffmpeg", Key: "log", Value: ""})
	r.label("ok", "{base}/ok.mp4")
	r.observe("截图成功", snapCall{url: "{base}/ok.mp4"})
	r.observeLogs("没有日志文件", snapRemoteLogDir)
}

// TestAPI_getSnap_missingBinary ffmpeg.bin 指向不存在的程序：子进程起不来，响应是默认截图，
// 目录里留下 0 字节的占位文件；官方版的子进程会把失败原因写进日志文件。
func TestAPI_getSnap_missingBinary(t *testing.T) {
	r := newSnapRig(t, "TestAPI_getSnap_missingBinary", harness.ConfigOverlay{Section: "ffmpeg", Key: "bin", Value: snapMissingBin})
	r.label("ok", "{base}/ok.mp4")
	r.observe("找不到 ffmpeg 回默认截图", snapCall{url: "{base}/ok.mp4"})
	r.observeTree("占位文件", snapRemoteRoot)
	r.observeLogs("日志里写着失败原因", snapRemoteLogDir)
}

// TestAPI_getSnap_defaultSnapMissing api.defaultSnap 指向不存在的文件：截图失败时没有默认图可回，响应是 404 页面；
// 成功的截图不受影响。
func TestAPI_getSnap_defaultSnapMissing(t *testing.T) {
	snapDefaultUnavailable(t, "TestAPI_getSnap_defaultSnapMissing", "./www/nonexist.png")
}

// TestAPI_getSnap_defaultSnapEmpty api.defaultSnap 为空：和文件不存在一样，截图失败时回 404 页面；
// timeout_sec 为负数时回纯文本这条路径也看一遍（还没成功过截图）。
func TestAPI_getSnap_defaultSnapEmpty(t *testing.T) {
	snapDefaultUnavailable(t, "TestAPI_getSnap_defaultSnapEmpty", "")
}

// snapDefaultUnavailable 用 api.defaultSnap=value 启动服务，依次请求失败、负数超时、成功三种情况并记录响应。
func snapDefaultUnavailable(t *testing.T, name, value string) {
	t.Helper()
	r := newSnapRig(t, name, harness.ConfigOverlay{Section: "api", Key: "defaultSnap", Value: value})
	r.observe("截图失败又没有默认图", snapCall{url: "{base}/none.mp4"})
	r.observe("负数超时（还没成功过）", snapCall{url: "{base}/neg.mp4", timeout: "-1"})
	r.observe("成功的截图不受影响", snapCall{url: "{base}/ok.mp4"})
	r.observe("成功之后失败仍然没有默认图", snapCall{url: "{base}/none2.mp4"})
}
