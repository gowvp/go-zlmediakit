package media

import (
	"encoding/hex"
	"errors"
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// mediaInfoGolden 是 media_mediainfo 金样的结构：每条用例是一个地址和虚拟主机开关，期望是解析结果或抛异常。
type mediaInfoGolden struct {
	Probe    string          `json:"probe"`
	Upstream string          `json:"upstream"`
	Cases    []mediaInfoCase `json:"cases"`
}

type mediaInfoCase struct {
	Name  string `json:"name"`
	Input struct {
		URLHex      string `json:"url_hex"`
		EnableVhost bool   `json:"enable_vhost"`
	} `json:"input"`
	Expect struct {
		Threw      bool   `json:"threw"`
		SchemaHex  string `json:"schema_hex"`
		HostHex    string `json:"host_hex"`
		Port       int    `json:"port"`
		VhostHex   string `json:"vhost_hex"`
		AppHex     string `json:"app_hex"`
		StreamHex  string `json:"stream_hex"`
		ParamsHex  string `json:"params_hex"`
		FullURLHex string `json:"full_url_hex"`
	} `json:"expect"`
}

// unhex 把金样里的十六进制串还原成字符串。
func unhex(t *testing.T, s string) string {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestMediaInfoMatchesOfficial 把官方 MediaInfo::parse 在 112 条地址、虚拟主机开关两态下的结果逐项对照，
// 包括会抛异常的写法（空地址、空主机、坏 IPv6、端口不是数字）。
func TestMediaInfoMatchesOfficial(t *testing.T) {
	var g mediaInfoGolden
	if err := golden.Load("media_mediainfo", &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Cases) < 200 {
		t.Fatalf("金样用例数 = %d", len(g.Cases))
	}
	for _, c := range g.Cases {
		t.Run(c.Name, func(t *testing.T) {
			url := unhex(t, c.Input.URLHex)
			got, err := ParseMediaInfo(url, c.Input.EnableVhost)
			if c.Expect.Threw {
				if !errors.Is(err, ErrBadMediaURL) {
					t.Fatalf("%q 应该解析失败，实际 %+v err=%v", url, got, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("%q 不应失败: %v", url, err)
			}
			e := c.Expect
			want := MediaInfo{
				MediaTuple: MediaTuple{Vhost: unhex(t, e.VhostHex), App: unhex(t, e.AppHex), Stream: unhex(t, e.StreamHex), Params: unhex(t, e.ParamsHex)},
				Port:       uint16(e.Port), FullURL: unhex(t, e.FullURLHex), Schema: unhex(t, e.SchemaHex), Host: unhex(t, e.HostHex),
			}
			if got != want {
				t.Errorf("%q\n got %+v\nwant %+v", url, got, want)
			}
		})
	}
}
