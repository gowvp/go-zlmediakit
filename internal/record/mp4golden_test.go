package record

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
)

const (
	// mp4GoldenDir 是官方版录出的 MP4 文件摘要金样目录（相对本包目录）。
	mp4GoldenDir = "../../testdata/golden/media/mp4write"
	// mediaDir 是测试样片目录。
	mediaDir = "../../testdata/media"
	// probeTimeout 是 ffprobe 读一个小文件的最长时间。
	probeTimeout = 60 * time.Second
)

// mp4Cases 和 conformance/mp4write_test.go 里官方版录制用的用例一一对应。
var mp4Cases = []struct {
	name      string
	src       string
	fastStart bool
}{
	{"h264_aac", "h264_aac.mp4", false},
	{"h265_aac", "h265_aac.mp4", false},
	{"g711a", "g711_alaw.wav", false},
	{"aac", "aac_44100.aac", false},
	{"h264_aac_faststart", "h264_aac.mp4", true},
	{"h264_audio_first", "h264_aac_nob.mp4", false},
	{"h265_audio_first", "h265_aac_nob.mp4", false},
	{"h265_10bit_aac", "h265_10bit_aac.mp4", false},
	{"h264_high10_aac", "h264_high10_aac.mp4", false},
}

// writeSource 把还原出的帧按到达顺序送进封装器，写出 MP4 文件，返回文件路径。
func writeSource(t *testing.T, src *flvSource, fastStart bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "out.mp4")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() // 尽力清理：测试里的临时文件
	m, err := NewMP4Muxer(f, fastStart)
	if err != nil {
		t.Fatal(err)
	}
	feedMuxer(t, src, m)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	keepForDebug(t, path)
	return path
}

// feedMuxer 把还原出的帧按官方版的路径（MediaSink 等轨道、补发缓存、前一级时间戳修正）送进封装器，不负责 Close。
func feedMuxer(t *testing.T, src *flvSource, m *MP4Muxer) {
	t.Helper()
	up := &upstreamStamp{stamps: map[media.TrackType]*media.Stamp{}}
	// 官方版先把轨道和帧交给 MediaSink：等所有轨道就绪后，才把缓存的帧按“先视频后音频”的顺序补发给录制。
	sink := media.NewSink(media.SinkConfig{
		WaitTrackReady: 10 * time.Second, WaitAddTrack: 3 * time.Second, WaitAudioData: time.Second,
		UnreadyFrameCache: 100, EnableAudio: true,
	}, media.SinkHandler{
		OnTrackReady: up.trackReady,
		OnAllTrackReady: func(tracks []media.Track) {
			up.allReady()
			for _, tr := range tracks {
				if err := m.AddTrack(tr); err != nil {
					t.Errorf("加轨道: %v", err)
				}
			}
		},
		OnFrame: func(f media.Frame) {
			if _, err := m.InputFrame(up.revise(f)); err != nil {
				t.Error(err)
			}
		},
	}, nil)
	sink.SetMuteAudio(false)
	// 官方版从 RTMP 元数据得知只有一种媒体时，只等一条轨道
	if err := sink.SetMaxTrackCount(len(src.tracks)); err != nil {
		t.Fatal(err)
	}
	for _, tr := range src.tracks {
		sink.AddTrack(tr)
	}
	for _, sf := range src.frames {
		if _, err := sink.InputFrame(sf.frame); err != nil {
			t.Fatal(err)
		}
	}
}

// keepForDebug 在设置了环境变量 RECORD_TEST_KEEP 时把写出的文件复制到该目录，方便用 ffprobe 手工检查。
func keepForDebug(t *testing.T, path string) {
	t.Helper()
	dir := os.Getenv("RECORD_TEST_KEEP")
	if dir == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, strings.ReplaceAll(t.Name(), "/", "_")+".mp4"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestMP4Muxer_matchesOracle 用和官方版同样的输入（样片经 FLV 拆出的帧）写 MP4，
// 摘要后和官方版录出的文件的金样逐项比较：文件类型、盒子排列、轨道参数、逐包时间戳大小和总时长。
func TestMP4Muxer_matchesOracle(t *testing.T) {
	for _, c := range mp4Cases {
		t.Run(c.name, func(t *testing.T) {
			src := loadFLVSource(t, filepath.Join(mediaDir, c.src))
			path := writeSource(t, src, c.fastStart)
			ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
			defer cancel()
			got, err := probe.Summarize(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(mp4GoldenDir, c.name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var want probe.FileSummary
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatal(err)
			}
			compareSummary(t, got, &want)
		})
	}
}

// compareSummary 逐项比较两份文件摘要，不放宽任何一项。
func compareSummary(t *testing.T, got, want *probe.FileSummary) {
	t.Helper()
	gj, err := json.MarshalIndent(got, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	wj, err := json.MarshalIndent(want, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if string(gj) == string(wj) {
		return
	}
	if got.FileType.Major != want.FileType.Major || len(got.Boxes) != len(want.Boxes) {
		t.Errorf("文件类型或盒子数量不同: got %v %d 个盒子, want %v %d 个盒子", got.FileType, len(got.Boxes), want.FileType, len(want.Boxes))
	}
	for i := range min(len(got.Boxes), len(want.Boxes)) {
		if got.Boxes[i] != want.Boxes[i] {
			t.Errorf("第 %d 个盒子不同: got %s, want %s", i, got.Boxes[i], want.Boxes[i])
			break
		}
	}
	if len(got.Packets) != len(want.Packets) {
		t.Errorf("包数量不同: got %d, want %d", len(got.Packets), len(want.Packets))
	}
	bad := 0
	for i := range min(len(got.Packets), len(want.Packets)) {
		if !samePacket(got.Packets[i], want.Packets[i]) && bad < 8 {
			bad++
			t.Errorf("第 %d 个包不同:\n got %+v\nwant %+v", i, got.Packets[i], want.Packets[i])
		}
	}
	if got.DurationMs != want.DurationMs {
		t.Errorf("总时长不同: got %d, want %d", got.DurationMs, want.DurationMs)
	}
	t.Errorf("摘要整体与金样不一致（轨道: got %+v, want %+v）", got.Streams, want.Streams)
}

// samePacket 比较两个包的各项（金样里不含包数据）。
func samePacket(a, b probe.Packet) bool {
	a.Data, b.Data = nil, nil
	return a.Stream == b.Stream && a.PTSMs == b.PTSMs && a.DTSMs == b.DTSMs && a.DurationMs == b.DurationMs &&
		a.HasPTS == b.HasPTS && a.HasDTS == b.HasDTS && a.Size == b.Size && a.Key == b.Key
}

// upstreamStamp 模拟录制之前的那一级时间戳修正：官方版在把帧交给 MP4 录制之前，先按轨道类型用 Stamp 折成相对时间戳
// （protocol.modify_stamp 默认值 2），并让后加入的轨道向“第一条”对齐。它保存轨道的就绪顺序，
// 官方用 unordered_map 存各轨道的 Stamp，“第一条”是遍历到的第一个，也就是最后就绪的那条。
type upstreamStamp struct {
	stamps map[media.TrackType]*media.Stamp
	order  []media.TrackType
}

// trackReady 在轨道就绪时给它建一个 Stamp。
func (u *upstreamStamp) trackReady(t media.Track) {
	typ := t.Codec().TrackType()
	u.stamps[typ] = media.NewStamp()
	u.order = append(u.order, typ)
}

// allReady 在全部轨道就绪时让其余的 Stamp 向第一个对齐。
func (u *upstreamStamp) allReady() {
	first := u.stamps[u.order[len(u.order)-1]]
	for _, typ := range u.order[:len(u.order)-1] {
		u.stamps[typ].SyncTo(first, 1)
	}
}

// revise 把帧的时间戳折成相对时间戳。
func (u *upstreamStamp) revise(f media.Frame) media.Frame {
	dts, pts := u.stamps[f.Codec.TrackType()].Revise(int64(f.DTS), int64(f.PTS), false)
	f.DTS, f.PTS = uint64(dts), uint64(pts)
	return f
}
