package rtsp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// sdpSampleDir 是 SDP 样本目录。
	sdpSampleDir = "../../testdata/rtsp/sdp"
	// sdpGoldenDir 是官方版对这些样本的实测结果（ANNOUNCE 状态加 getMediaList 轨道）。
	sdpGoldenDir = "../../testdata/golden/rtsp/sdp"
)

// sdpGolden 是金样文件的结构，和 conformance/rtsp_sdp_test.go 录制的格式一致。
type sdpGolden struct {
	Steps []struct {
		Method string `json:"method"`
		Status int    `json:"status"`
		Reason string `json:"reason"`
	} `json:"steps"`
	Found  bool             `json:"found"`
	Tracks []map[string]any `json:"tracks"`
}

// setupStageSamples 列出官方版在 SETUP 阶段就断开连接、因此金样里没有轨道的样本。
// 这些行为属于会话层（SETUP 校验），由 ZLM-31 的 RTSP 服务端卡覆盖；SDP 解析本身只检查可用。
var setupStageSamples = map[string]string{
	"struct_dup_audio":            "第二个音频段被忽略，推流时 SETUP 第二路被断开",
	"struct_dup_video":            "第二个视频段被忽略，推流时 SETUP 第二路被断开",
	"struct_no_control":           "没有 control，SETUP 地址按 streamid 规则拼接后被官方断开",
	"struct_text_and_video":       "text 段不是可用轨道，SETUP 阶段被断开",
	"vendor_dahua_h264_aac_onvif": "含 application 段，SETUP 阶段被断开",
}

// trackJSON 把轨道信息转成金样里 getMediaList 的字段形式，数值统一成 float64 方便比较。
func trackJSON(i media.TrackInfo) map[string]any {
	m := map[string]any{
		"codec_id":      float64(i.CodecID),
		"codec_id_name": i.CodecName,
		"codec_type":    float64(i.CodecType),
		"ready":         i.Ready,
	}
	if i.CodecType == media.TrackVideo {
		m["width"], m["height"], m["fps"] = float64(i.Width), float64(i.Height), i.FPS
	} else {
		m["sample_rate"], m["channels"], m["sample_bit"] = float64(i.SampleRate), float64(i.Channels), float64(i.SampleBit)
	}
	return m
}

// goTracks 解析 SDP 并生成可用轨道的信息，遇到官方会断开连接的错误时返回 err。
func goTracks(text string) (tracks []map[string]any, err error) {
	for _, st := range ParseSDP(text).AvailableTracks() {
		info, ok, e := st.TrackInfo()
		if e != nil {
			return nil, e
		}
		if ok {
			tracks = append(tracks, trackJSON(info))
		}
	}
	return tracks, nil
}

// TestParseSDP_oracleGolden 对每个样本比较 Go 解析结果和官方版实测结果：
// ANNOUNCE 403 对应没有可用段；断开连接对应建轨道报错；成功时轨道列表一致。
// 官方 getMediaList 的轨道顺序是内部 map 的遍历顺序，两条轨道时恰好和 SDP 里的顺序相反，
// 所以比较前把 Go 的结果倒过来（轨道顺序属于媒体信息模块，不由 SDP 解析决定）。
func TestParseSDP_oracleGolden(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(sdpSampleDir, "*.sdp"))
	if err != nil || len(files) == 0 {
		t.Fatalf("没有找到 SDP 样本: %v", err)
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".sdp")
		t.Run(name, func(t *testing.T) {
			text, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(sdpGoldenDir, name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var g sdpGolden
			if err := json.Unmarshal(raw, &g); err != nil {
				t.Fatal(err)
			}
			checkSDPCase(t, name, string(text), &g)
		})
	}
}

// checkSDPCase 按金样里 ANNOUNCE 的结果分情况核对。
func checkSDPCase(t *testing.T, name, text string, g *sdpGolden) {
	sdp := ParseSDP(text)
	if len(g.Steps) == 0 {
		t.Fatal("金样没有 ANNOUNCE 步骤")
	}
	switch ann := g.Steps[0]; {
	case ann.Status == 403:
		if sdp.Available() {
			t.Fatal("官方回 403，Go 认为可用")
		}
	case ann.Reason == "closed":
		if _, err := goTracks(text); err == nil {
			t.Fatal("官方断开连接，Go 没有报错")
		}
	default:
		if !sdp.Available() {
			t.Fatal("官方接受，Go 认为不可用")
		}
		if why, skip := setupStageSamples[name]; skip {
			t.Logf("不比较轨道（%s）", why)
			return
		}
		compareTracks(t, text, g)
	}
}

// compareTracks 比较 Go 生成的轨道和金样里的轨道。
func compareTracks(t *testing.T, text string, g *sdpGolden) {
	got, err := goTracks(text)
	if err != nil {
		t.Fatalf("Go 建轨道失败: %v", err)
	}
	slices.Reverse(got)
	want := g.Tracks
	if len(want) == 0 && len(got) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("轨道不一致\n Go: %s\n官方: %s", mustJSON(t, got), mustJSON(t, want))
	}
}

// mustJSON 把值编码成 JSON 文字用于失败信息，编码失败直接让测试失败。
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
