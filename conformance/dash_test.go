package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// 这路流只开启 fMP4 切片，目录消失才能证明最后一批文件也已清理。
	dashDir  = "/live/dash128/"
	dashDisk = "/opt/media/bin/www" + dashDir + "dash.mpd"
)

// dashManifest 保留播放必需的层级，避免把错放在其他节点的字段也算作有效信息。
type dashManifest struct {
	XMLName   xml.Name `xml:"urn:mpeg:dash:schema:mpd:2011 MPD"`
	Type      string   `xml:"type,attr"`
	Published string   `xml:"publishTime,attr"`
	Adapt     struct {
		Mime string `xml:"mimeType,attr"`
		Rep  struct {
			Codecs    string `xml:"codecs,attr"`
			Bandwidth int    `xml:"bandwidth,attr"`
			List      struct {
				Scale int `xml:"timescale,attr"`
				Init  struct {
					URL string `xml:"sourceURL,attr"`
				} `xml:"Initialization"`
				Timeline []struct {
					Start    int `xml:"t,attr"`
					Duration int `xml:"d,attr"`
				} `xml:"SegmentTimeline>S"`
				Files []struct {
					URL string `xml:"media,attr"`
				} `xml:"SegmentURL"`
			} `xml:"SegmentList"`
		} `xml:"Representation"`
	} `xml:"Period>AdaptationSet"`
}

// dashServer 让两个版本都在隔离目录按同一参数生成两片的窗口，未覆盖后缀的用例直接测默认配置。
func dashServer(t *testing.T, ext string) (harness.Server, *harness.HookServer) {
	t.Helper()
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if target.External() {
		t.Skip("需要独立调整切片参数和播放鉴权")
	}
	harness.RequireFFmpeg(t)
	hs := harness.StartHookServer(t)
	opts := []harness.ConfigOverlay{
		hlsOverlay("protocol", "enable_hls_fmp4", "1"), hlsOverlay("protocol", "enable_hls", "0"),
		hlsOverlay("protocol", "hls_save_path", "./www"), hlsOverlay("protocol", "continue_push_ms", "0"),
		hlsOverlay("hls", "segDur", "1"), hlsOverlay("hls", "segNum", "2"), hlsOverlay("hls", "deleteDelaySec", "2"),
	}
	if ext != "" {
		opts = append(opts, hlsOverlay("hls", "fmp4SegExt", ext))
	}
	return harness.StartServer(t, harness.StartOptions{Hook: hs, HookNames: []string{"on_play"}, ExtraOverlays: opts}), hs
}

// dashGet 直接检查 HTTP 响应，动态时间、文件名和 Cookie 只在当前播放会话内比较。
func dashGet(t *testing.T, srv harness.Server, path string, status int, cookie string) hlsFetched {
	t.Helper()
	var headers []harness.Header
	if cookie != "" {
		headers = append(headers, harness.Header{Name: "Cookie", Value: cookie})
	}
	resp, err := hlsFetch(srv, path, headers)
	if err != nil || resp.status != status {
		t.Fatalf("%s 预期 %d，实际 %d，错误 %v，响应 %.240s", path, status, resp.status, err, resp.body)
	}
	return resp
}

// dashCookie 确认播放会话已建立，后续清单和媒体片都必须用这份凭证。
func dashCookie(t *testing.T, resp hlsFetched) string {
	t.Helper()
	cookie, _, _ := strings.Cut(resp.header.Get("Set-Cookie"), ";")
	if !strings.HasPrefix(cookie, "ZLM_HTTP_COOKIE=") {
		t.Fatalf("播放 Cookie 缺失 %v", resp.header)
	}
	return cookie
}

// TestDASHPlayback 在滑窗后读取真实 MPD，按它给出的地址抓取音画并验证收尾。
// 允许超长：同一播放会话要持续到磁盘回收，按时间顺序核对凭证、窗口和最终清单。
func TestDASHPlayback(t *testing.T) {
	for _, ext := range []string{"", ".m4s"} {
		t.Run("suffix"+ext, func(t *testing.T) {
			srv, hs := dashServer(t, ext)
			push := recordLivePush(t, srv, "dash128")
			waitRecordSource(t, srv, "dash128", "hls.fmp4", true)
			first := dashGet(t, srv, dashDir+"dash.mpd", 200, "")
			cookie := dashCookie(t, first)
			if !strings.HasPrefix(first.header.Get("Content-Type"), "application/dash+xml") {
				t.Fatal(first.header)
			}
			var manifest dashManifest
			shellWaitFor(t, "DASH 窗口前移", func() bool {
				resp := dashGet(t, srv, dashDir+"dash.mpd", 200, cookie)
				manifest = dashManifest{}
				if err := xml.Unmarshal(resp.body, &manifest); err != nil {
					t.Fatalf("%v %.600s", err, resp.body)
				}
				entries := manifest.Adapt.Rep.List.Timeline
				return len(entries) == 2 && entries[0].Start > 0
			})
			if ext == "" {
				ext = ".mp4"
			}
			dashDecode(t, srv, manifest, ext, cookie)
			hlsMustRecords(t, hs, hlsPlayHook, 1)
			if err := push.Stop(); err != nil {
				t.Fatalf("结束推流 %v %s", err, push.Logs())
			}
			waitRecordSource(t, srv, "dash128", "hls.fmp4", false)
			disk, ok := hlsRemoteText(t, srv, dashDisk)
			if !ok || !strings.Contains(disk, `type="static"`) || !strings.Contains(disk, `mediaPresentationDuration="PT`) {
				t.Fatalf("关流后磁盘清单错误 %s", disk)
			}
			if got := dashGet(t, srv, dashDir+"dash.mpd", 200, cookie); string(got.body) != disk {
				t.Fatalf("关流后未返回磁盘清单 %s", got.body)
			}
			if err := hlsWaitGone(t, srv, dashDisk); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// dashDecode 按 MPD 的顺序取初始化段和两段媒体，核对带宽、时间轴及 HLS 对同一批文件的引用。
func dashDecode(t *testing.T, srv harness.Server, m dashManifest, ext, cookie string) {
	t.Helper()
	rep := m.Adapt.Rep
	list := rep.List
	t.Logf("MPD %+v", m)
	if m.Type != "dynamic" || m.Published == "" || m.Adapt.Mime != "video/mp4" || rep.Codecs != "avc1.42c00c,mp4a.40.2" || list.Scale != 1000 || list.Init.URL != "init.mp4" || len(list.Files) != 2 {
		t.Fatalf("清单错误 %+v", m)
	}
	index := dashGet(t, srv, dashDir+"hls.fmp4.m3u8", 200, cookie)
	if !bytes.Contains(index.body, []byte(`#EXT-X-MAP:URI="init.mp4"`)) {
		t.Fatal(string(index.body))
	}
	init := dashGet(t, srv, dashDir+list.Init.URL, 200, cookie)
	sample := init.body
	duration := 0
	for i, file := range list.Files {
		stamp := list.Timeline[i]
		if stamp.Start != list.Timeline[0].Start+duration || stamp.Duration <= 0 || !strings.HasSuffix(file.URL, ext) || !bytes.Contains(index.body, []byte("\n"+file.URL+"\n")) {
			t.Fatalf("媒体片错误 %+v %s", file, index.body)
		}
		duration += stamp.Duration
		sample = append(sample, dashGet(t, srv, dashDir+file.URL, 200, cookie).body...)
	}
	if want := (len(sample) - len(init.body)) * 8000 / duration; rep.Bandwidth != want {
		t.Fatalf("码率 %d，按实际文件计算应为 %d", rep.Bandwidth, want)
	}
	ctx, cancel := context.WithTimeout(t.Context(), hlsFileTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-count_frames", "-show_entries", "stream=codec_name,width,height,sample_rate,nb_read_frames", "-of", "compact", "pipe:0")
	cmd.Stdin = bytes.NewReader(sample)
	out, err := cmd.CombinedOutput()
	t.Logf("窗口 %d ms，解码 %s", duration, out)
	if err != nil || !regexp.MustCompile(`codec_name=h264\|width=320\|height=240\|nb_read_frames=[1-9][0-9]+`).Match(out) || !regexp.MustCompile(`codec_name=aac\|sample_rate=44100\|nb_read_frames=[1-9][0-9]+`).Match(out) {
		t.Fatalf("解码失败 %v %s", err, out)
	}
}

// TestDASHAccess 先授权同源 HLS，再切换成拒绝，验证 MPD 不能跳过播放鉴权或跨流使用凭证。
func TestDASHAccess(t *testing.T) {
	srv, hs := dashServer(t, ".m4s")
	recordLivePush(t, srv, "dash128")
	waitRecordSource(t, srv, "dash128", "hls.fmp4", true)
	allow := dashCookie(t, dashGet(t, srv, dashDir+"hls.fmp4.m3u8", 200, ""))
	hs.SetHandler(hlsPlayHook, harness.HookHandler{Body: []byte(`{"code":-1,"msg":"deny"}`)})
	dashGet(t, srv, dashDir+"dash.mpd", 200, allow)
	hlsMustRecords(t, hs, hlsPlayHook, 1)
	denied := dashCookie(t, dashGet(t, srv, dashDir+"dash.mpd?token=no", 401, ""))
	dashGet(t, srv, dashDir+"dash.mpd?token=no", 401, denied)
	dashGet(t, srv, dashDir+"init.mp4", 401, denied)
	hlsMustRecords(t, hs, hlsPlayHook, 2)
	dashGet(t, srv, "/live/dash128b/dash.mpd", 401, allow)
	hlsMustRecords(t, hs, hlsPlayHook, 3)
	for i, call := range hs.Records() {
		var body struct{ Schema, Stream string }
		want := "dash128"
		if i == 2 {
			want += "b"
		}
		if err := json.Unmarshal(call.Body, &body); err != nil || body.Schema != "hls.fmp4" || body.Stream != want {
			t.Fatalf("鉴权对象错误 %s %v", call.Body, err)
		}
	}
}
