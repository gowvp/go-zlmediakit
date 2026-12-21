package conformance

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
)

const (
	// muteFrameMS 是官方静音 AAC 每帧的时长：8000Hz 下 1024 个采样为 128 毫秒。
	muteFrameMS = 128
	// muteWarmMS 是推流后先累计的媒体时长，保证后面的事件录像有足够的回溯内容。
	muteWarmMS = 2500
	// muteSkewMS 允许音频比视频多或少两帧收尾，屏蔽两路轨道到达先后的差别。
	muteSkewMS = 2 * muteFrameMS
	// muteBackMS、muteForwardMS 是事件录像向前回溯和向后继续录的时长。
	muteBackMS    = 1500
	muteForwardMS = 1000
	// muteQuietPeak 是静音判定的最大振幅（16 位采样），官方静音帧解码后只有极小的底噪。
	muteQuietPeak = 64
)

// muteStream 是一条录像轨道里对外可见的参数。
type muteStream struct {
	Type       string `json:"type"`
	Codec      string `json:"codec"`
	SampleRate int    `json:"sampleRate,omitempty"`
	Channels   int    `json:"channels,omitempty"`
}

// muteClip 汇总一个录像文件里和静音音轨有关的实际内容，只保留不随时序变化的结论。
type muteClip struct {
	Streams []muteStream `json:"streams"`
	// AudioDeltaMs 是音频包相邻解码时间差的去重结果，静音帧必须恒为 128 毫秒。
	AudioDeltaMs []int64 `json:"audioDeltaMs,omitempty"`
	// AudioStartsNearZero 表示音频第一包紧贴文件起点，不能整体后移。
	AudioStartsNearZero *bool `json:"audioStartsNearZero,omitempty"`
	// AudioMatchesVideo 表示音频末包与视频末包相差不超过两帧。
	AudioMatchesVideo *bool `json:"audioMatchesVideo,omitempty"`
	// Quiet 表示音频解码结果的最大振幅不超过 muteQuietPeak。
	Quiet *bool `json:"quiet,omitempty"`
}

// muteCase 对应一个黑盒场景：开关补音、录像方式。
type muteCase struct {
	name       string
	muteOption string // protocol.add_mute_audio 的取值
	continuous bool   // 是否开连续录像
	task       bool   // 是否开事件录像
}

// muteStreamsOf 把 ffprobe 的轨道转成文档里的稳定字段。
func muteStreamsOf(m *probe.Media) []muteStream {
	var out []muteStream
	for _, s := range m.Streams {
		out = append(out, muteStream{Type: s.Type, Codec: s.Codec, SampleRate: s.SampleRate, Channels: s.Channels})
	}
	return out
}

// muteFirstIndex 返回第一条指定类型轨道的序号，没有时为 -1。
func muteFirstIndex(m *probe.Media, kind string) int {
	for _, s := range m.Streams {
		if s.Type == kind {
			return s.Index
		}
	}
	return -1
}

// muteScanPackets 遍历所有包，返回音频首包时间、音频和视频的末包时间，以及音频相邻包时间差的去重结果。
func muteScanPackets(m *probe.Media, audioIdx, videoIdx int) (first, aLast, vLast int64, deltas []int64) {
	first = -1
	seen := map[int64]bool{}
	for _, p := range m.Packets {
		switch p.Stream {
		case audioIdx:
			if first < 0 {
				first = p.DTSMs
			} else if d := p.DTSMs - aLast; !seen[d] {
				seen[d] = true
				deltas = append(deltas, d)
			}
			aLast = p.DTSMs
		case videoIdx:
			vLast = p.DTSMs
		}
	}
	return first, aLast, vLast, deltas
}

// muteAnalyze 读取录像文件，给出轨道参数、音频帧间隔、与视频的对齐情况和是否静音。
// 没有音频轨时只返回轨道列表，这样关闭补音的场景也能用同一份文档格式比较。
func muteAnalyze(t *testing.T, path string) muteClip {
	t.Helper()
	m, err := probe.Run(t.Context(), path, probe.Options{})
	if err != nil {
		t.Fatalf("解析录像失败 %v", err)
	}
	doc := muteClip{Streams: muteStreamsOf(m)}
	audioIdx := muteFirstIndex(m, "audio")
	if audioIdx < 0 {
		return doc
	}
	first, aLast, vLast, deltas := muteScanPackets(m, audioIdx, muteFirstIndex(m, "video"))
	near := first >= 0 && first <= muteFrameMS
	match := aLast-vLast <= muteSkewMS && vLast-aLast <= muteSkewMS
	quiet := muteIsQuiet(t, path)
	doc.AudioDeltaMs, doc.AudioStartsNearZero, doc.AudioMatchesVideo, doc.Quiet = deltas, &near, &match, &quiet
	return doc
}

// muteIsQuiet 把音频完整解码成 16 位采样，必须有数据且最大振幅不超过 muteQuietPeak。
func muteIsQuiet(t *testing.T, path string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), recordLiveWait)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-i", path, "-map", "0:a:0", "-f", "s16le", "-").Output()
	if err != nil {
		t.Fatalf("解码静音音轨失败 %v", err)
	}
	peak := 0
	for i := 0; i+1 < len(out); i += 2 {
		v := int(int16(binary.LittleEndian.Uint16(out[i:])))
		peak = max(peak, v, -v)
	}
	t.Logf("%s 解码 %d 字节，最大振幅 %d", filepath.Base(path), len(out), peak)
	return len(out) > 0 && peak <= muteQuietPeak
}

// muteFetch 从服务器取回一个录像文件到本地临时目录。
func muteFetch(t *testing.T, srv harness.Server, remote string) string {
	t.Helper()
	body := hlsWaitFile(t, srv, remote, func(b string) bool { return strings.Contains(b, "moov") })
	path := filepath.Join(t.TempDir(), filepath.Base(remote))
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// muteProgress 等所有已有轨道都累计到指定的媒体时长，按实收帧推进而不是固定睡眠。
func muteProgress(t *testing.T, srv harness.Server, want int) {
	t.Helper()
	shellWaitFor(t, "轨道累计媒体时长", func() bool {
		tracks, _ := taskAPI(t, srv, "getMediaInfo")["tracks"].([]any)
		for _, track := range tracks {
			if ms, _ := track.(map[string]any)["duration"].(float64); ms < float64(want) {
				return false
			}
		}
		return len(tracks) > 0
	})
}

// muteHookFile 把 on_record_mp4 回调里的文件路径换成服务器里的完整路径。
func muteHookFile(t *testing.T, h *harness.HookServer) string {
	t.Helper()
	calls, err := h.WaitFor(recordHookPath, 1, recordLiveWait)
	if err != nil {
		t.Fatal(err)
	}
	var info struct {
		FilePath string `json:"file_path"`
	}
	if err := json.Unmarshal(calls[0].Body, &info); err != nil {
		t.Fatal(err)
	}
	rel := recordFileRE.FindString(info.FilePath)
	if rel == "" {
		t.Fatalf("回调路径异常 %s", calls[0].Body)
	}
	return recordLiveRoot + rel
}

// muteRun 在一个独立服务里推纯视频流，按场景开启录像，返回各录像文件的分析结果。
// 允许超长：连续录像与事件录像要在同一条流上按固定顺序开关，拆开会丢失它们同时在录的前提。
func muteRun(t *testing.T, srv harness.Server, h *harness.HookServer, tc muteCase) (any, error) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	addr := "rtmp://" + harness.ServerAddr(srv, srv.Ports().RTMP) + "/live/" + recordLiveStream
	p, err := harness.PushRTMP(ctx, addr, harness.StreamSpec{Video: "h264", Width: 320, Height: 240, FPS: taskFPS})
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := p.Stop(); err != nil {
			t.Errorf("结束推流失败 %v %s", err, p.Logs())
		}
	}()
	waitTracksReady(t, srv, recordLiveStream)
	if tc.continuous {
		taskAPI(t, srv, "startRecord", "type", "1")
	}
	muteProgress(t, srv, muteWarmMS)
	out := map[string]muteClip{}
	if tc.task {
		taskAPI(t, srv, "startRecordTask", "path", "clip.mp4", "back_ms", strconv.Itoa(muteBackMS), "forward_ms", strconv.Itoa(muteForwardMS))
		out["task"] = muteAnalyze(t, muteFetch(t, srv, recordLiveRoot+"clip.mp4"))
	}
	if tc.continuous {
		taskAPI(t, srv, "stopRecord", "type", "1")
		out["continuous"] = muteAnalyze(t, muteFetch(t, srv, muteHookFile(t, h)))
	}
	return out, nil
}

// TestRecordMuteAudio 纯视频 RTMP 推流时，连续录像和事件录像都要带上补出的静音 AAC 音轨；
// 关闭 add_mute_audio 后录像里只有视频。官方在同样输入下的录像内容就是期望。
func TestRecordMuteAudio(t *testing.T) {
	harness.RequireFFmpeg(t)
	for _, tc := range []muteCase{
		{name: "continuous", muteOption: "1", continuous: true},
		{name: "task", muteOption: "1", task: true},
		{name: "both", muteOption: "1", continuous: true, task: true},
		{name: "off", muteOption: "0", continuous: true, task: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := harness.StartHookServer(t)
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestRecordMuteAudio_" + tc.name, Mutates: "推入纯视频 RTMP 流并录像", Start: harness.StartOptions{
				Hook: h, HookNames: []string{"on_record_mp4"},
				ExtraOverlays: []harness.ConfigOverlay{
					hlsOverlay("protocol", "add_mute_audio", tc.muteOption),
					hlsOverlay("protocol", "continue_push_ms", "0"),
					hlsOverlay("general", "mergeWriteMS", "0"),
				},
			}})
			c.Doc("录像内容", func(srv harness.Server) (any, error) { return muteRun(t, srv, h, tc) })
		})
	}
}
