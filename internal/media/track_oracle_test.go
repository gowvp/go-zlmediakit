package media

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// oracleTracksGolden 是 conformance 金样 TestMedia_trackInfo.json 里和轨道有关的部分：
// 每条观测是一次 getMediaInfo 响应，响应体是官方版真实输出。
const oracleTracksGolden = "../../testdata/golden/conformance/TestMedia_trackInfo.json"

// ignoredPlaceholder 匹配金样里被规则抹掉的易变值（形如 "<ignored:frames>"），读取前换成 0，轨道的稳定字段不受影响。
var ignoredPlaceholder = regexp.MustCompile(`"<ignored:[a-z_0-9]+>"`)

// oracleTrack 是官方版 getMediaInfo 里一条轨道的稳定字段。
type oracleTrack struct {
	CodecID    int     `json:"codec_id"`
	CodecName  string  `json:"codec_id_name"`
	CodecType  int     `json:"codec_type"`
	Ready      bool    `json:"ready"`
	Width      int     `json:"width"`
	Height     int     `json:"height"`
	FPS        float64 `json:"fps"`
	SampleRate int     `json:"sample_rate"`
	Channels   int     `json:"channels"`
	SampleBit  int     `json:"sample_bit"`
}

// loadOracleTracks 读取金样，返回 流名 -> 轨道列表。
func loadOracleTracks(t *testing.T) map[string][]oracleTrack {
	t.Helper()
	raw, err := os.ReadFile(filepath.FromSlash(oracleTracksGolden))
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Observations []struct {
			Response struct {
				BodyText string `json:"body_text"`
			} `json:"response"`
		} `json:"observations"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	out := map[string][]oracleTrack{}
	for _, o := range g.Observations {
		body := ignoredPlaceholder.ReplaceAllString(o.Response.BodyText, "0")
		var r struct {
			Stream string        `json:"stream"`
			Tracks []oracleTrack `json:"tracks"`
		}
		if err := json.Unmarshal([]byte(body), &r); err != nil {
			t.Fatalf("解析金样响应体: %v", err)
		}
		out[r.Stream] = r.Tracks
	}
	return out
}

// tracksFromMaterials 按金样里的流名，用同参数的素材喂出本包的轨道：
// 视频、AAC 用 testdata/media 里的码流，G.711 是固定参数轨道。
func tracksFromMaterials(t *testing.T, stream string) []Track {
	t.Helper()
	video := func(file string, codec CodecID) Track {
		var tr Track = NewH264Track(nil, nil, nil)
		if codec == CodecH265 {
			tr = NewH265Track(nil, nil, nil, nil)
		}
		feed(t, tr, annexBFrames(t, readMaterial(t, file), codec, 40))
		return tr
	}
	aac := func(file string) Track {
		tr, err := NewAACTrack(nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tr.Input(Frame{Data: readMaterial(t, file), Prefix: ADTSHeaderLen}); err != nil {
			t.Fatal(err)
		}
		return tr
	}
	g711 := func(codec CodecID) Track {
		tr, err := NewG711Track(codec, nil)
		if err != nil {
			t.Fatal(err)
		}
		return tr
	}
	switch stream {
	case "h264_aac":
		return []Track{aac("aac_44100.aac"), video("h264_320x240_15.h264", CodecH264)}
	case "h265_g711a":
		return []Track{g711(CodecG711A), video("h265_640x360_25.h265", CodecH265)}
	case "h264_g711u":
		return []Track{g711(CodecG711U), video("h264_1280x720_30.h264", CodecH264)}
	case "aac_48000":
		return []Track{aac("aac_48000.aac")}
	}
	t.Fatalf("金样里有未知的流 %q", stream)
	return nil
}

// TestTrackInfoMatchesOfficial 官方版推流后 getMediaInfo 报告的轨道参数（编码、就绪、宽高、帧率、采样率、声道、位深）
// 必须和本包用同参数素材算出的 Info 一致。frames、duration、key_frames、gop_* 取决于取样时刻，不比较（金样里已被抹掉）；
// loss 属于 API 层按流所属线程生成的字段，不在轨道模型里。
func TestTrackInfoMatchesOfficial(t *testing.T) {
	golden := loadOracleTracks(t)
	if len(golden) != 4 {
		t.Fatalf("金样里有 %d 条流，期望 4", len(golden))
	}
	for stream, want := range golden {
		t.Run(stream, func(t *testing.T) {
			got := tracksFromMaterials(t, stream)
			if len(got) != len(want) {
				t.Fatalf("轨道数 %d，官方 %d", len(got), len(want))
			}
			for i, w := range want {
				info := got[i].Info()
				if int(info.CodecID) != w.CodecID || info.CodecName != w.CodecName || int(info.CodecType) != w.CodecType || info.Ready != w.Ready {
					t.Fatalf("轨道 %d 基本字段 Go=%+v 官方=%+v", i, info, w)
				}
				if info.CodecType == TrackAudio && (info.SampleRate != w.SampleRate || info.Channels != w.Channels || info.SampleBit != w.SampleBit) {
					t.Fatalf("轨道 %d 音频参数 Go=%+v 官方=%+v", i, info, w)
				}
				if info.CodecType == TrackVideo && (info.Width != w.Width || info.Height != w.Height || info.FPS != w.FPS) {
					t.Fatalf("轨道 %d 视频参数 Go=%+v 官方=%+v", i, info, w)
				}
			}
		})
	}
}
