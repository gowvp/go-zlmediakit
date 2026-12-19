package conformance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// recordRootDir 是官方镜像里 MP4 录像的默认根目录（protocol.mp4_save_path 默认 ./mp4_root，相对可执行文件目录）；
	// Go 版测试台把 /opt/media/ 下的路径映射到运行目录，所以两边用同一个路径取文件。
	recordRootDir = "/opt/media/bin/mp4_root"
	// recordFileTimeout 是把录像目录取回本机的最长时间。
	recordFileTimeout = 30 * time.Second
	// recordHookPath 是录像完成时服务回调的路径。
	recordHookPath = "/index/hook/on_record_mp4"
)

// recordFileRE 匹配录像文件相对路径里「日期/日期-时间-序号.mp4」的部分，日期和时间取决于运行时刻。
var recordFileRE = regexp.MustCompile(`\d{4}-\d{2}-\d{2}/\d{4}-\d{2}-\d{2}-\d{2}-\d{2}-\d{2}-\d+\.mp4$`)

// recordCase 启动带 on_record_mp4 回调的用例，并用 RTP 推一路 H264 流 rtp/<stream>，等到流上线再返回。
func recordCase(t *testing.T, name, stream string, overlays ...harness.ConfigOverlay) *harness.Case {
	t.Helper()
	c := harness.NewCase(t, harness.CaseOptions{
		Name: name, Mutates: "开 RTP 收流端口并录制 rtp/" + stream,
		Start: harness.StartOptions{HookNames: []string{"on_record_mp4"}, ExtraOverlays: overlays},
	})
	port := rtpOpen(c, "port", "0", "stream_id", stream)
	rtpSend(t, rtpUDPConn(t, port), rtpPackets(t, 0x2001), false)
	rtpWaitInfo(t, c, stream, true)
	return c
}

// recordCall 调一次录制接口：type 是录制类型，stream 是 rtp 应用下的流名。
func recordCall(c *harness.Case, api, typ, stream string, extra ...string) harness.Response {
	args := append([]string{"type", typ, "vhost", "__defaultVhost__", "app", "rtp", "stream", stream}, extra...)
	return c.HTTP(harness.API(api, args...), append(snapParamsRules(), ignoredNumberBodyLengthRule("无"))...)
}

// recordHookRules 是 on_record_mp4 请求里随运行变化的字段：文件名里有日期时间，大小、时长取决于收到的帧，
// 其余字段（app、stream、vhost、folder 的相对部分、url 的相对部分、params）逐字比对。
func recordHookRules() []harness.Rule {
	return []harness.Rule{
		{In: harness.InHeader("Host"), Equals: "{{hook.host}}", Reason: "容器访问宿主 Hook 的主机名与端口"},
		{In: harness.InHeader("Content-Length"), Shape: `[0-9]+`, Tag: "content_length", Reason: "体里有随时刻变化的文件名和路径，字节数不同；体本身逐字比对"},
		volatileRule("mediaServerId", `.+`, "server_id", "mediaServerId 取自各服务自己的配置"),
		volatileRule("file_name", `\d{4}-\d{2}-\d{2}-\d{2}-\d{2}-\d{2}-\d+\.mp4`, "file_name", "文件名是开始录制的时间加序号"),
		volatileRule("file_path", `.*/record/rtp/[^/]+/\d{4}-\d{2}-\d{2}/\d{4}-\d{2}-\d{2}-\d{2}-\d{2}-\d{2}-\d+\.mp4`, "file_path", "绝对路径的根目录各服务不同，日期和时间随运行时刻变化"),
		volatileRule("file_size", `[0-9]+`, "file_size", "文件大小取决于收到的帧"),
		volatileRule("folder", `.*/record/rtp/[^/]+/`, "folder", "绝对路径的根目录各服务不同"),
		volatileRule("start_time", `[0-9]+`, "start_time", "开始录制的 UNIX 时间"),
		volatileRule("time_len", `[0-9.]+`, "time_len", "录像时长取决于收到的帧"),
		volatileRule("url", `record/rtp/[^/]+/\d{4}-\d{2}-\d{2}/\d{4}-\d{2}-\d{2}-\d{2}-\d{2}-\d{2}-\d+\.mp4`, "url", "下载用的相对地址，日期时间随运行时刻变化"),
	}
}

// recordDiskDoc 把某一路流的录像目录整棵取回成 doc 观测：每个文件的相对路径（日期时间换成占位）、
// 大小、sha256 和 ffprobe 看到的轨道与时长；目录不存在记成 exists:false。
func recordDiskDoc(t *testing.T, c *harness.Case, name, stream string) {
	t.Helper()
	recordDiskDocAt(t, c, name, recordRootDir+"/record/rtp/"+stream)
}

// recordDiskDocAt 和 recordDiskDoc 一样，只是目录由调用方给出（自定义保存路径的场合）。
func recordDiskDocAt(t *testing.T, c *harness.Case, name, remote string) {
	t.Helper()
	c.Doc(name, func(srv harness.Server) (any, error) {
		root := filepath.Join(t.TempDir(), "tree")
		ctx, cancel := context.WithTimeout(context.Background(), recordFileTimeout)
		defer cancel()
		if err := srv.CopyFrom(ctx, remote, root); err != nil {
			if errors.Is(err, harness.ErrRemoteNotExist) {
				return map[string]any{"exists": false}, nil
			}
			return nil, err
		}
		return recordTreeDoc(root)
	})
}

// recordTreeDoc 遍历取回的目录，生成按相对路径排序的文件列表文档。
func recordTreeDoc(root string) (any, error) {
	var files []map[string]any
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		doc, err := recordFileDoc(root, path)
		files = append(files, doc)
		return err
	})
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(files, func(a, b map[string]any) int {
		return compareStrings(a["path"].(string), b["path"].(string))
	})
	return map[string]any{"exists": true, "files": files}, nil
}

// compareStrings 比较两个字符串，供排序使用。
func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// recordFileDoc 生成单个录像文件的文档：路径、大小、哈希和 ffprobe 结果。
func recordFileDoc(root, path string) (map[string]any, error) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(recordMaskTimes(data))
	doc := map[string]any{
		"path": recordFileRE.ReplaceAllString(filepath.ToSlash(rel), "<date>/<time>.mp4"),
		"size": len(data), "sha256": hex.EncodeToString(sum[:]),
	}
	probe, err := recordProbe(path)
	if err != nil {
		return doc, err
	}
	doc["ffprobe"] = probe
	return doc, nil
}

// recordMaskTimes 返回把 mvhd、tkhd、mdhd 三种盒子里的创建时间和修改时间清零后的副本：这两个字段是写文件的当前时间，
// 每次运行都不同，其余字节要求两个服务逐字节一致。
func recordMaskTimes(data []byte) []byte {
	out := bytes.Clone(data)
	for _, tag := range []string{"mvhd", "tkhd", "mdhd"} {
		for off := 0; ; {
			i := bytes.Index(out[off:], []byte(tag))
			if i < 0 {
				break
			}
			at := off + i + 4 // 版本字节的位置
			off += i + 4
			width := 8 // 版本 0：创建、修改时间各 4 字节
			if at < len(out) && out[at] == 1 {
				width = 16 // 版本 1：各 8 字节
			}
			if at+4+width <= len(out) {
				clear(out[at+4 : at+4+width])
			}
		}
	}
	return out
}

// recordProbe 用 ffprobe 取文件的轨道、帧数和时长；ffprobe 缺失时跳过这一项的记录并报错，让用例明确失败。
func recordProbe(path string) (any, error) {
	out, err := exec.Command("ffprobe", "-v", "error", "-count_frames", "-show_entries",
		"stream=codec_name,codec_type,width,height,nb_read_frames,duration:format=format_name,duration",
		"-of", "json", path).Output()
	if err != nil {
		return nil, err
	}
	var v any
	return v, json.Unmarshal(out, &v)
}

// TestRecord_mp4Flow RTP 推流上线后走一遍 MP4 录制：开始前 isRecording 为 false；startRecord 成功后为 true，
// 重复 startRecord 仍回成功；类型 0（hls）和 1（mp4）互不影响；非法类型 99 回「start record failed」；
// stopRecord 之后为 false，重复 stopRecord 仍回成功。停止后磁盘上有 record/rtp/<stream>/<日期>/<日期-时间-序号>.mp4，
// 并收到一次 on_record_mp4 回调。
func TestRecord_mp4Flow(t *testing.T) {
	c := recordCase(t, "TestRecord_mp4Flow", "rec1")
	recordCall(c, "isRecording", "1", "rec1")
	recordCall(c, "startRecord", "1", "rec1")
	recordCall(c, "isRecording", "1", "rec1")
	recordCall(c, "isRecording", "0", "rec1")
	recordCall(c, "startRecord", "1", "rec1")
	recordCall(c, "startRecord", "99", "rec1")
	recordCall(c, "isRecording", "99", "rec1")
	recordCall(c, "stopRecord", "1", "rec1")
	recordCall(c, "isRecording", "1", "rec1")
	recordCall(c, "stopRecord", "1", "rec1")
	c.HookWait(recordHookPath, 1, rtpPollTimeout, recordHookRules()...)
	recordDiskDoc(t, c, "停止后的录像目录", "rec1")
}

// recordCustomRoot 是自定义保存路径用例里的根目录，位于两个服务都能写的可执行文件目录下。
const recordCustomRoot = "/opt/media/bin/custom_rec"

// TestRecord_customPath startRecord 带 customized_path 时，录像落在 <customized_path>/record/<app>/<stream>/ 下，
// 默认根目录下没有文件；回调里的 folder、file_path 也指向自定义目录。
func TestRecord_customPath(t *testing.T) {
	c := recordCase(t, "TestRecord_customPath", "rec2")
	recordCall(c, "startRecord", "1", "rec2", "customized_path", "./custom_rec")
	recordCall(c, "stopRecord", "1", "rec2")
	c.HookWait(recordHookPath, 1, rtpPollTimeout, recordHookRules()...)
	recordDiskDocAt(t, c, "自定义目录", recordCustomRoot+"/record/rtp/rec2")
	recordDiskDoc(t, c, "默认目录没有文件", "rec2")
}

// TestRecord_deleteEffects deleteRecordDirectory 删除真实录像：先按 period 和 name 删单个文件，重复删除得 -1，
// 再删整个目录；目录删完之后连同空的上级目录一起消失。
func TestRecord_deleteEffects(t *testing.T) {
	c := recordCase(t, "TestRecord_deleteEffects", "rec4")
	recordCall(c, "startRecord", "1", "rec4")
	recordCall(c, "stopRecord", "1", "rec4")
	calls := c.HookWait(recordHookPath, 1, rtpPollTimeout, recordHookRules()...)
	var hook struct {
		FileName string `json:"file_name"`
	}
	if err := json.Unmarshal(calls[0].Body, &hook); err != nil || len(hook.FileName) < len("2006-01-02") {
		c.Fatalf("on_record_mp4 的体里没有 file_name：%s", calls[0].Body)
	}
	rules := append(snapParamsRules(), recordPathRule(), recordFileNameRule(), ignoredNumberBodyLengthRule("根目录长度因环境而异"))
	del := func(extra ...string) {
		args := append([]string{"vhost", "__defaultVhost__", "app", "rtp", "stream", "rec4"}, extra...)
		c.HTTP(harness.API("deleteRecordDirectory", args...), rules...)
	}
	c.SetVar("record_period", hook.FileName[:len("2006-01-02")])
	c.SetVar("record_name", hook.FileName)
	del("period", "{{record_period}}", "name", "{{record_name}}")
	del("period", "{{record_period}}", "name", "{{record_name}}")
	recordDiskDoc(t, c, "删掉文件后的目录", "rec4")
	del()
	recordDiskDoc(t, c, "删掉目录后", "rec4")
}

// recordFileNameRule 规范化删除接口响应里 path 末尾的日期和文件名（取决于运行时刻）。
func recordFileNameRule() harness.Rule {
	return harness.Rule{
		In: harness.InBody, Regex: `"path" : "[^"]*/(\d{4}-\d{2}-\d{2}/\d{4}-\d{2}-\d{2}-\d{2}-\d{2}-\d{2}-\d+\.mp4)"`, Shape: `.+`, Tag: "recordfile", Optional: true,
		Reason: "path 末尾的日期目录和文件名随运行时刻变化",
	}
}
