package httpx

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// statusGolden 是 http_status 金样的结构，字段和探针输出一一对应。
type statusGolden struct {
	Probe    string `json:"probe"`
	Upstream string `json:"upstream"`
	Cases    []struct {
		Name  string `json:"name"`
		Input struct {
			Code int `json:"code"`
		} `json:"input"`
		Expect struct {
			Msg string `json:"msg"`
		} `json:"expect"`
	} `json:"cases"`
}

// TestStatusMessageMatchesOfficial 用官方版金样逐个核对 -3 到 600 以及几个极端值的状态文字，含表外一律 "Internal Server Error"。
func TestStatusMessageMatchesOfficial(t *testing.T) {
	var g statusGolden
	if err := golden.Load("http_status", &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Cases) < 600 {
		t.Fatalf("金样只有 %d 个用例", len(g.Cases))
	}
	for _, c := range g.Cases {
		if got := StatusMessage(c.Input.Code); got != c.Expect.Msg {
			t.Errorf("StatusMessage(%d) = %q，官方版 %q", c.Input.Code, got, c.Expect.Msg)
		}
	}
}
