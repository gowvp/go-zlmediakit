package vod

import (
	"encoding/json"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// fixture 是仓内真实双轨样本，每次测试独立打开。
const fixture = "../../testdata/media/h264_aac_nob.mp4"

type packetInfo struct {
	Type  string  `json:"codec_type"`
	DTS   float64 `json:"dts_time,string"`
	PTS   float64 `json:"pts_time,string"`
	Size  string  `json:"size"`
	Flags string  `json:"flags"`
}

// TestSampleTable 按轨道逐帧和 ffprobe 对照。MP4 编辑列表会改变起点，统一减去每个轨道首个 DTS，再比较时间、大小与关键帧。
func TestSampleTable(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("未安装 ffprobe")
	}
	for _, file := range []string{fixture, "../../testdata/media/h264_aac.mp4", "../../testdata/media/h265_aac_nob.mp4"} {
		t.Run(file, func(t *testing.T) {
			m, err := openMovie(file)
			if err != nil {
				t.Fatal(err)
			}
			defer m.file.Close()
			b, err := exec.CommandContext(t.Context(), "ffprobe", "-v", "error", "-show_packets", "-show_entries", "packet=codec_type,dts_time,pts_time,size,flags", "-of", "json", file).Output()
			if err != nil {
				t.Fatal(err)
			}
			var doc struct{ Packets []packetInfo }
			if err = json.Unmarshal(b, &doc); err != nil {
				t.Fatal(err)
			}
			if len(m.samples) != len(doc.Packets) || len(m.headers) != 2 {
				t.Fatalf("样本 %d/%d，轨道 %d", len(m.samples), len(doc.Packets), len(m.headers))
			}
			comparePackets(t, m, doc.Packets)
		})
	}
}

// comparePackets 逐个消耗对应轨道的期望值，不依赖文件内音视频交错的顺序。毫秒取整误差小于 1 毫秒。
func comparePackets(t *testing.T, m *movie, packets []packetInfo) {
	byType := map[string][]packetInfo{}
	starts := map[string]float64{}
	for _, pkt := range packets {
		if len(byType[pkt.Type]) == 0 {
			starts[pkt.Type] = pkt.DTS
		}
		byType[pkt.Type] = append(byType[pkt.Type], pkt)
	}
	for i, s := range m.samples {
		pkt, err := s.packet()
		if err != nil {
			t.Fatal(err)
		}
		kind, header := "video", 5
		if pkt.Type == rtmp.TypeAudio {
			kind, header = "audio", 2
		}
		if len(byType[kind]) == 0 {
			t.Fatalf("多余样本 %d %s", i, kind)
		}
		want := byType[kind][0]
		byType[kind] = byType[kind][1:]
		if strconv.Itoa(len(pkt.Payload)-header) != want.Size || math.Abs(float64(pkt.Timestamp)-(want.DTS-starts[kind])*1000) > 1 {
			t.Fatalf("样本 %d 大小 %d，时间 %d，期望 %+v", i, len(pkt.Payload)-header, pkt.Timestamp, want)
		}
		if kind == "video" && (pkt.IsVideoKeyFrame() != strings.HasPrefix(want.Flags, "K") || math.Abs(float64(s.cts)-(want.PTS-want.DTS)*1000) > 1) {
			t.Fatalf("视频样本 %d 合成偏移 %d，期望 %+v", i, s.cts, want)
		}
	}
}
