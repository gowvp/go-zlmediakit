package conformance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

const (
	// rtspSDPDir 是 SDP 样本目录（相对 conformance 目录），一个文件一个样本，文件名就是用例名。
	rtspSDPDir = "../testdata/rtsp/sdp"
	// rtspSDPGoldenDir 是官方版对这些样本的观察结果金样目录。
	rtspSDPGoldenDir = "../testdata/golden/rtsp/sdp"
	// rtspSDPRegistWait 是 RECORD 成功后等媒体源登记出来的最长时间。
	rtspSDPRegistWait = 3 * time.Second
	// rtspSDPPollInterval 是轮询 getMediaInfo 的间隔。
	rtspSDPPollInterval = 100 * time.Millisecond
)

// rtspSDPResult 是官方版对一个 SDP 样本的全部可见反应：每一步 RTSP 请求的状态，
// 以及流是否登记出来、登记出来的轨道。
type rtspSDPResult struct {
	Steps  []rtspwire.Step  `json:"steps"`
	Found  bool             `json:"found"`
	Tracks []map[string]any `json:"tracks"`
}

// rtspSDPVolatileTrackKeys 是 getMediaInfo 轨道里随运行变化的字段，不进金样：
// 帧数、关键帧数、GOP 统计和丢包率都取决于收到了多少数据和什么时候取的样。
var rtspSDPVolatileTrackKeys = []string{"frames", "key_frames", "gop_interval_ms", "gop_size", "duration", "loss"}

// TestRTSP_sdpTracks 把每个 SDP 样本用 ANNOUNCE 推给服务端，再用 getMediaInfo 读出它解析出的轨道，
// 和金样逐项比较（金样由官方版录制，ZLM_RECORD=1 时写入）。样本来源见 testdata/rtsp/README.md。
func TestRTSP_sdpTracks(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(rtspSDPDir, "*.sdp"))
	if err != nil || len(files) == 0 {
		t.Fatalf("没有找到 SDP 样本: %v", err)
	}
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if target != harness.TargetOracle {
		harness.PendingGo(t, "ZLM-31", "实现 RTSP 服务端（ANNOUNCE、SETUP、RECORD）后，让 Go 版也跑这些样本并删除本行")
	}
	// 关掉自动补静音音轨：它是复用器的行为，不是 SDP 解析的结果，留着会让只有视频的样本多出一条音频轨
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{{Section: "protocol", Key: "add_mute_audio", Value: "0"}}})
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".sdp")
		t.Run(name, func(t *testing.T) {
			sdp, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			checkRTSPSDPGolden(t, name, observeSDP(t, srv, name, string(sdp)))
		})
	}
}

// observeSDP 走一遍 ANNOUNCE、SETUP、RECORD、一个探测 RTP 包，再读 getMediaInfo，返回官方版的全部反应。
// 某一步失败（状态码不是 200）后面的步骤照样尝试能做的，因为失败本身也是金样的一部分。
func observeSDP(t *testing.T, srv harness.Server, stream, sdp string) rtspSDPResult {
	t.Helper()
	addr := fmt.Sprintf("127.0.0.1:%d", srv.Ports().RTSP)
	p, err := rtspwire.NewPublisher(addr, fmt.Sprintf("rtsp://%s/live/%s", addr, stream))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = p.Close() // 尽力清理：测试结束关连接
	}()
	res := rtspSDPResult{}
	if p.Announce(sdp) {
		p.SetupAll(sdp)
		if p.Record() {
			if err := p.SendProbeRTP(); err != nil {
				t.Fatal(err)
			}
			res.Found, res.Tracks = waitMediaInfoTracks(srv, stream)
		}
	}
	res.Steps = p.Steps
	return res
}

// waitMediaInfoTracks 轮询 getMediaInfo，直到流登记出来或超过 rtspSDPRegistWait，返回是否找到和过滤后的轨道。
func waitMediaInfoTracks(srv harness.Server, stream string) (bool, []map[string]any) {
	q := url.Values{"secret": {srv.Secret()}, "schema": {"rtsp"}, "vhost": {"__defaultVhost__"}, "app": {"live"}, "stream": {stream}}
	api := srv.HTTPBaseURL() + "/index/api/getMediaInfo?" + q.Encode()
	deadline := time.Now().Add(rtspSDPRegistWait)
	for {
		if found, tracks := fetchTracks(api); found {
			return true, tracks
		}
		if time.Now().After(deadline) {
			return false, nil
		}
		time.Sleep(rtspSDPPollInterval) // 轮询间隔：是否登记由返回内容判断，上面有总期限
	}
}

// fetchTracks 请求一次 getMediaInfo，code 为 0 时返回过滤掉易变字段的轨道。
func fetchTracks(api string) (bool, []map[string]any) {
	resp, err := http.Get(api)
	if err != nil {
		return false, nil
	}
	defer func() {
		_ = resp.Body.Close() // 尽力清理：只读响应体
	}()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return false, nil
	}
	var r struct {
		Code   int              `json:"code"`
		Tracks []map[string]any `json:"tracks"`
	}
	if json.Unmarshal(body, &r) != nil || r.Code != 0 {
		return false, nil
	}
	for _, tr := range r.Tracks {
		for _, k := range rtspSDPVolatileTrackKeys {
			delete(tr, k)
		}
	}
	return true, r.Tracks
}

// checkRTSPSDPGolden 录制模式写金样，否则读金样逐字节比较。
func checkRTSPSDPGolden(t *testing.T, name string, got rtspSDPResult) {
	t.Helper()
	raw, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	path := filepath.Join(rtspSDPGoldenDir, name+".json")
	if os.Getenv("ZLM_RECORD") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取金样 %s: %v\n提示: ZLM_TARGET=oracle ZLM_RECORD=1 go test ./conformance -run TestRTSP_sdpTracks", path, err)
	}
	if !bytes.Equal(raw, want) {
		t.Fatalf("与金样 %s 不一致:\n实际:\n%s\n金样:\n%s", path, raw, want)
	}
}
