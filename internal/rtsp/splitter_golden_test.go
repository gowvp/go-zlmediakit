package rtsp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

const (
	// framingCaseDir 是分帧用例目录，framingGoldenDir 是官方版对这些用例的实测结果。
	framingCaseDir   = "../../testdata/rtsp/framing"
	framingGoldenDir = "../../testdata/golden/rtsp/framing"
)

// framingResp 和 framingResult 是金样的结构，和 conformance/rtsp_framing_test.go 录制的格式一致。
type framingResp struct {
	AfterChunk int    `json:"after_chunk"`
	Status     int    `json:"status"`
	Reason     string `json:"reason"`
	CSeq       string `json:"cseq"`
	BodyLen    int    `json:"body_len"`
}

type framingResult struct {
	Responses []framingResp `json:"responses"`
	Closed    bool          `json:"closed"`
}

// modelServer 用最小的会话规则把分帧结果还原成“客户端看到的响应”：OPTIONS 回 200，
// 其余方法（包括变长正文模式下得到的空请求）回 403 并断开，交织帧不回应。
// 这和官方 RtspSession::onWholeRtspPacket 里和分帧相关的部分一致，其余方法的语义由会话层卡覆盖。
func modelServer(t *testing.T, c *rtspwire.FramingCase) framingResult {
	t.Helper()
	sp := &Splitter{}
	sp.EnableInterleaved(c.Setup)
	res := framingResult{Responses: []framingResp{}}
	for i := range c.Chunks {
		pkts, err := sp.Feed(c.Bytes(i))
		for _, p := range pkts {
			if p.Kind != PacketRequest {
				continue
			}
			r := framingResp{AfterChunk: i, Status: 200, Reason: "OK", CSeq: strconv.Itoa(p.Request.CSeq())}
			if p.Request.Method != "OPTIONS" {
				r.Status, r.Reason = 403, "Forbidden"
			}
			res.Responses = append(res.Responses, r)
			if r.Status != 200 {
				res.Closed = true
				return res
			}
		}
		if err != nil {
			res.Closed = true
			return res
		}
	}
	return res
}

// TestSplitter_oracleGolden 对每个分帧用例比较 Go 分帧器和官方版实测的响应序列、连接是否被关闭。
func TestSplitter_oracleGolden(t *testing.T) {
	cases, err := rtspwire.LoadFramingCases(framingCaseDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(framingGoldenDir, c.Name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var want framingResult
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatal(err)
			}
			if got := modelServer(t, c); !reflect.DeepEqual(got, want) {
				t.Fatalf("和官方版不一致\n Go: %s\n官方: %s", mustJSON(t, got), mustJSON(t, want))
			}
		})
	}
}
