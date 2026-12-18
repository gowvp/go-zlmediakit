package media

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// codecGolden 是 media_codec 金样的结构，字段必须和探针输出一一对应。
type codecGolden struct {
	Probe    string `json:"probe"`
	Upstream string `json:"upstream"`
	Cases    []struct {
		Name  string `json:"name"`
		Input struct {
			ID      *int    `json:"id"`
			NameHex *string `json:"name_hex"`
		} `json:"input"`
		Expect struct {
			Name        string `json:"name"`
			TrackType   int    `json:"track_type"`
			TrackString string `json:"track_string"`
			CodecID     *int   `json:"codec_id"`
		} `json:"expect"`
	} `json:"cases"`
}

// TestCodecTableMatchesOfficial 用官方版的编码名称表金样逐项核对：
// 0 到 23 是已知编码，负数、24 以上、极值全部是 invalid；名字查询不区分大小写且按 C 字符串截断。
func TestCodecTableMatchesOfficial(t *testing.T) {
	var g codecGolden
	if err := golden.Load("media_codec", &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Cases) == 0 {
		t.Fatal("金样没有用例")
	}
	for _, c := range g.Cases {
		t.Run(c.Name, func(t *testing.T) {
			switch {
			case c.Input.ID != nil:
				checkCodecByID(t, CodecID(*c.Input.ID), c.Expect.Name, c.Expect.TrackType, c.Expect.TrackString)
			case c.Input.NameHex != nil:
				name, err := golden.Hex(*c.Input.NameHex)
				if err != nil {
					t.Fatal(err)
				}
				if got := CodecByName(string(name)); int(got) != *c.Expect.CodecID {
					t.Fatalf("CodecByName(%q) = %d，官方 %d", name, got, *c.Expect.CodecID)
				}
				if got := TrackTypeByName(string(name)); int(got) != c.Expect.TrackType {
					t.Fatalf("TrackTypeByName(%q) = %d，官方 %d", name, got, c.Expect.TrackType)
				}
			default:
				t.Fatal("用例既没有 id 也没有 name_hex")
			}
		})
	}
}

// checkCodecByID 校验按编号查到的名字、轨道类型和轨道类型文字。
func checkCodecByID(t *testing.T, id CodecID, name string, trackType int, trackString string) {
	t.Helper()
	if got := id.Name(); got != name {
		t.Fatalf("CodecID(%d).Name() = %q，官方 %q", id, got, name)
	}
	if got := id.TrackType(); int(got) != trackType {
		t.Fatalf("CodecID(%d).TrackType() = %d，官方 %d", id, got, trackType)
	}
	if got := id.TrackType().String(); got != trackString {
		t.Fatalf("轨道类型文字 = %q，官方 %q", got, trackString)
	}
}

// TestCodecNameRoundTrip 每个已知编码的名字都能查回自己，TrackTitle 的文字是 invalid。
func TestCodecNameRoundTrip(t *testing.T) {
	for id := range CodecID(24) {
		if got := CodecByName(id.Name()); got != id {
			t.Errorf("CodecByName(%q) = %d，期望 %d", id.Name(), got, id)
		}
	}
	if got := TrackTitle.String(); got != "invalid" {
		t.Errorf("TrackTitle.String() = %q，官方是 invalid", got)
	}
}
