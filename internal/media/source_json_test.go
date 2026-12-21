package media

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/jsonx"
	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// ignoredPrefix 是金样里「随运行变化的字段」的占位前缀：这类字段只比较类型（字符串占位对应数字）。
const ignoredPrefix = "<ignored:"

// goldenMediaInfoBody 读出官方版 TestMedia_videoOnlyTracks 金样里 getMediaInfo 的响应体。
func goldenMediaInfoBody(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(golden.Root(), "testdata", "golden", "conformance", "TestMedia_videoOnlyTracks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Observations []struct {
			Response struct {
				BodyText string `json:"body_text"`
			} `json:"response"`
		} `json:"observations"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Observations) == 0 {
		t.Fatalf("金样格式不对: %v", err)
	}
	v, err := jsonx.Parse([]byte(doc.Observations[0].Response.BodyText))
	if err != nil {
		t.Fatal(err)
	}
	return v.(map[string]any)
}

// videoOnlySource 构造和金样里一样的流：RTMP 推流来源，视频 H264 加静音补出的 AAC，开着 HLS 录制。
func videoOnlySource(t *testing.T) *Source {
	t.Helper()
	clk := newFakeClock()
	video, err := NewFactory().NewTrack(CodecH264, TrackParams{}, clk.now)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range h264Config(t)[:4] {
		if _, err := video.Input(f); err != nil {
			t.Fatal(err)
		}
	}
	audio, err := NewAACTrack(muteAudioConfig, clk.now)
	if err != nil {
		t.Fatal(err)
	}
	s := NewSource(SchemaRTMP, MediaTuple{Vhost: DefaultVhost, App: "live", Stream: "video_only"}, false, clk.now)
	s.SetOrigin(&fakeOrigin{
		typ:       OriginRTMPPush,
		sock:      &SockInfo{PeerIP: "1.2.3.4", PeerPort: 5555, LocalIP: "5.6.7.8", LocalPort: 1935, Identifier: "1-2"},
		tracks:    []Track{audio, video},
		recording: map[RecordKind]bool{RecordHLS: true},
	})
	return s
}

// sameShape（允许超长：对象、数组、标量三种情况放在同一个 switch 里更清楚）比较金样和实际值：金样里的占位只要求实际类型对（ip、sockid 是字符串，其余是数字）；对象要求键集合完全相同并递归比较；
// 其余值逐项相等。skip 里的路径（点号连接，数组下标用 [*]）不比较值，只要键存在，用来跳过取决于素材内容的字段。
func sameShape(t *testing.T, path string, want, got any, skip map[string]bool) {
	t.Helper()
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok || len(g) != len(w) {
			t.Errorf("%s: 键集合不同\n want %v\n got  %v", path, keysOf(w), keysOf(g))
			return
		}
		for k, wv := range w {
			gv, ok := g[k]
			if !ok {
				t.Errorf("%s.%s: 缺少", path, k)
				continue
			}
			sameShape(t, path+"."+k, wv, gv, skip)
		}
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			t.Errorf("%s: 数组长度 %d，期望 %d", path, len(g), len(w))
			return
		}
		for i := range w {
			sameShape(t, path+"[*]", w[i], g[i], skip)
		}
	default:
		if skip[path] {
			return
		}
		if s, ok := want.(string); ok && strings.HasPrefix(s, ignoredPrefix) {
			isText := s == ignoredPrefix+"ip>" || s == ignoredPrefix+"sockid>"
			if _, gotText := got.(string); isText != gotText || (!isText && !isNumber(got)) {
				t.Errorf("%s: 占位 %s 的类型不对，实际 %T %v", path, s, got, got)
			}
			return
		}
		if !equalScalar(want, got) {
			t.Errorf("%s: 期望 %v(%T)，实际 %v(%T)", path, want, want, got, got)
		}
	}
}

// keysOf 返回对象的键，用于错误信息。
func keysOf(m map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// isNumber 判断值是不是数字（整型、无符号、浮点）。
func isNumber(v any) bool {
	switch v.(type) {
	case int, int64, uint64, uint32, float64, json.Number:
		return true
	}
	return false
}

// equalScalar 比较两个标量；数字按数值比较，不区分整型和浮点型（输出时的格式由 jsonx 决定，另有测试）。
func equalScalar(a, b any) bool {
	if isNumber(a) && isNumber(b) {
		return toFloat(a) == toFloat(b)
	}
	return a == b
}

// toFloat 把数字统一成 float64。
func toFloat(v any) float64 {
	switch x := v.(type) {
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case uint64:
		return float64(x)
	case uint32:
		return float64(x)
	case float64:
		return x
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return 0
		}
		return f
	}
	return 0
}

// TestSourceJSONMatchesOfficial 流的 JSON 对象与官方 getMediaInfo 金样（只推视频、补静音）逐字段对照：
// 键集合、类型、固定值（编码、宽高、采样参数、就绪、来源类型和文字、地址）全部一致，
// 随运行变化的字段只比较类型。帧率、GOP 取决于素材码流，不比较值。
func TestSourceJSONMatchesOfficial(t *testing.T) {
	want := goldenMediaInfoBody(t)
	delete(want, "code") // code 是接口层加的，不属于流对象
	s := videoOnlySource(t)
	raw, err := jsonx.Marshal(s.JSON(true))
	if err != nil {
		t.Fatal(err)
	}
	got, err := jsonx.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	skip := map[string]bool{".tracks[*].fps": true, ".tracks[*].gop_size": true, ".tracks[*].gop_interval_ms": true,
		".tracks[*].key_frames": true, ".tracks[*].frames": true, ".tracks[*].duration": true,
		".tracks[*].loss": true, ".originSock.identifier": true}
	sameShape(t, "", want, got, skip)
}

// TestSourceJSONWithoutLoss getMediaList 在线程不对时没有 loss 字段；没有来源时 originSock 是 null、轨道为空数组。
func TestSourceJSONWithoutLoss(t *testing.T) {
	s := videoOnlySource(t)
	for _, tr := range s.JSON(false)["tracks"].([]any) {
		if _, ok := tr.(map[string]any)["loss"]; ok {
			t.Error("withLoss=false 时不应有 loss")
		}
	}
	bare := newTestSource(SchemaRTMP, "bare").JSON(false)
	if sock, has := bare["originSock"]; !has || sock != nil {
		t.Errorf("没有来源时 originSock 应是 null，实际 %v", sock)
	}
	if tr := bare["tracks"].([]any); tr == nil || len(tr) != 0 {
		t.Errorf("没有来源时 tracks 应是空数组，实际 %v", tr)
	}
	raw, err := jsonx.Marshal(bare)
	if err != nil || !strings.Contains(string(raw), "\"originSock\" : null") || !strings.Contains(string(raw), "\"tracks\" : []") {
		t.Errorf("输出里 originSock 应为 null、tracks 为空数组: %s %v", raw, err)
	}
}

// TestTrackLossFallback 官方把 codec_type 当编码 ID 换轨道类型，音频（1）被当成 H265 换成视频，
// 所以音频和视频轨道都取到视频的丢包率 0.5（官方版 getMediaInfo 实测两条轨道 loss 相同）。
func TestTrackLossFallback(t *testing.T) {
	s := videoOnlySource(t)
	tracks := s.JSON(true)["tracks"].([]any)
	// 轨道顺序是音频、视频。
	if tracks[0].(map[string]any)["loss"] != 0.5 || tracks[1].(map[string]any)["loss"] != 0.5 {
		t.Errorf("loss = %v %v", tracks[0].(map[string]any)["loss"], tracks[1].(map[string]any)["loss"])
	}
}

// registOrigin 是实现了 RegistLossRater 的来源：on 控制注册通知是否带 loss，取值固定。
type registOrigin struct {
	fakeOrigin
	on bool
}

// LossRate 返回普通查询的丢包率。
func (o *registOrigin) LossRate(TrackType) float32 { return 3 }

// RegistLoss 返回注册通知是否带 loss。
func (o *registOrigin) RegistLoss() bool { return o.on }

// RegistLossRate 返回注册通知里的丢包率。
func (o *registOrigin) RegistLossRate(TrackType, string) float32 { return 100 }

// TestRegistJSONLoss 注册通知的 loss：来源实现了 RegistLossRater 且声明带 loss 时用它的取值，
// 声明不带时轨道里没有 loss 字段；没有实现的来源，国标推流带当前丢包率（假来源固定返回 0.5），其余不带。
func TestRegistJSONLoss(t *testing.T) {
	loss := func(s *Source) any {
		tracks := s.RegistJSON()["tracks"].([]any)
		v, ok := tracks[0].(map[string]any)["loss"]
		if !ok {
			return "absent"
		}
		return v
	}
	s := videoOnlySource(t)
	o := &registOrigin{fakeOrigin: *s.getOrigin().(*fakeOrigin), on: true}
	s.SetOrigin(o)
	if got := loss(s); got != 100.0 {
		t.Errorf("带 loss 的来源应取注册取值 100，实际 %v", got)
	}
	o.on = false
	if got := loss(s); got != "absent" {
		t.Errorf("声明不带 loss 时应没有该字段，实际 %v", got)
	}
	rtp := videoOnlySource(t)
	if got := loss(rtp); got != "absent" {
		t.Errorf("RTMP 推流的注册通知不带 loss，实际 %v", got)
	}
	gb := videoOnlySource(t)
	gb.SetOrigin(&fakeOrigin{typ: OriginRTPPush, tracks: rtp.getOrigin().(*fakeOrigin).tracks})
	if got := loss(gb); got != 0.5 {
		t.Errorf("国标推流的注册通知应带当前丢包率 0.5，实际 %v", got)
	}
}
