package conformance

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

const (
	// rtspFramingDir 是分帧用例目录，rtspFramingGoldenDir 是官方版的实测结果。
	rtspFramingDir       = "../testdata/rtsp/framing"
	rtspFramingGoldenDir = "../testdata/golden/rtsp/framing"
	// rtspFramingPartialWait 是写完一块（后面还有）后等响应的时间：用来确认“数据不全时服务端不回应”。
	// 不能少等：少了会把“还没来得及回”误判成“不回”。
	rtspFramingPartialWait = 150 * time.Millisecond
	// rtspFramingFinalWait 是写完最后一块后等响应的时间。
	rtspFramingFinalWait = 500 * time.Millisecond
	// rtspFramingCloseWait 是最后确认连接有没有被服务端关闭的等待时间。
	rtspFramingCloseWait = 300 * time.Millisecond
	// rtspFramingSetupSDP 是 setup 用例握手用的 SDP：一路 H264 视频。
	rtspFramingSetupSDP = "v=0\r\no=- 0 0 IN IP4 0.0.0.0\r\ns=x\r\nc=IN IP4 0.0.0.0\r\nt=0 0\r\n" +
		"m=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=control:trackID=0\r\n"
)

// framingResponse 是服务端的一个响应：在第几块数据写入之后收到的，以及状态和回显的 CSeq。
type framingResponse struct {
	AfterChunk int    `json:"after_chunk"`
	Status     int    `json:"status"`
	Reason     string `json:"reason"`
	CSeq       string `json:"cseq"`
	BodyLen    int    `json:"body_len"`
}

// framingResult 是一个分帧用例的全部可见反应：收到的响应序列，以及最后连接是否被服务端关闭。
type framingResult struct {
	Responses []framingResponse `json:"responses"`
	Closed    bool              `json:"closed"`
}

// TestRTSP_framing 把 testdata/rtsp/framing 里的原始字节依次写给服务端，记录响应序列和连接是否被关闭，
// 和官方版录制的金样比较。覆盖粘包、半包、LF 结尾、Content-Length 异常、超长头、"$" 交织帧混入等。
func TestRTSP_framing(t *testing.T) {
	cases, err := rtspwire.LoadFramingCases(rtspFramingDir)
	if err != nil {
		t.Fatal(err)
	}
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if target != harness.TargetOracle {
		harness.PendingGo(t, "ZLM-31", "实现 RTSP 服务端的请求分帧后，让 Go 版也跑这些用例并删除本行")
	}
	srv := harness.StartServer(t, harness.StartOptions{})
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			checkRTSPFramingGolden(t, c.Name, observeFraming(t, srv, c))
		})
	}
}

// observeFraming 连接服务端（需要时先握手），逐块写入数据并收集响应。
func observeFraming(t *testing.T, srv harness.Server, c *rtspwire.FramingCase) framingResult {
	t.Helper()
	addr := fmt.Sprintf("127.0.0.1:%d", srv.Ports().RTSP)
	var cl *rtspwire.Client
	if c.Setup {
		p, err := rtspwire.NewPublisher(addr, "rtsp://"+addr+"/live/framing_"+c.Name)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = p.Close() // 尽力清理：测试结束关连接
		}()
		if !p.Announce(rtspFramingSetupSDP) || p.SetupAll(rtspFramingSetupSDP) == 0 {
			t.Fatalf("握手失败: %+v", p.Steps)
		}
		cl = p.Conn()
	} else {
		var err error
		if cl, err = rtspwire.Dial(addr); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = cl.Close() // 尽力清理：测试结束关连接
		}()
	}
	return runFramingChunks(t, cl, c)
}

// runFramingChunks 写入各块数据，每块之后读一轮响应；连接被关闭就提前结束。
func runFramingChunks(t *testing.T, cl *rtspwire.Client, c *rtspwire.FramingCase) framingResult {
	t.Helper()
	res := framingResult{Responses: []framingResponse{}}
	for i := range c.Chunks {
		if err := cl.Write(c.Bytes(i)); err != nil {
			res.Closed = true
			return res
		}
		wait := rtspFramingPartialWait
		if i == len(c.Chunks)-1 {
			wait = rtspFramingFinalWait
		}
		closed := collectResponses(cl, i, wait, &res)
		if closed {
			res.Closed = true
			return res
		}
	}
	res.Closed = cl.IsClosed(rtspFramingCloseWait)
	return res
}

// collectResponses 连续读响应直到超时；读到连接关闭返回 true。
func collectResponses(cl *rtspwire.Client, chunk int, wait time.Duration, res *framingResult) bool {
	for {
		r, err := cl.ReadResponse(wait)
		if err != nil {
			var ne net.Error
			return !(errors.As(err, &ne) && ne.Timeout())
		}
		cseq := ""
		if v, ok := r.Header("CSeq"); ok {
			cseq = v
		}
		res.Responses = append(res.Responses, framingResponse{
			AfterChunk: chunk, Status: r.Status, Reason: r.Reason, CSeq: cseq, BodyLen: len(r.Body),
		})
	}
}

// checkRTSPFramingGolden 把结果和金样比较；ZLM_RECORD=1 时写入金样。
func checkRTSPFramingGolden(t *testing.T, name string, got framingResult) {
	t.Helper()
	raw, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	path := filepath.Join(rtspFramingGoldenDir, name+".json")
	if os.Getenv("ZLM_RECORD") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取金样 %s: %v\n提示: ZLM_TARGET=oracle ZLM_RECORD=1 go test ./conformance -run TestRTSP_framing", path, err)
	}
	if !bytes.Equal(raw, want) {
		t.Fatalf("与金样 %s 不一致:\n实际:\n%s\n金样:\n%s", path, raw, want)
	}
}
