package conformance

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

const (
	// 首次挑战后在同一连接重试，最终响应必须在时限内到达，超时不能代表通过。
	authWait = 10 * time.Second
	// 固定不存在的流，鉴权通过后应收到找不到流的明确响应。
	authPath = "/live/chk30"
	// 测试台将所选的 Hook 地址配置到该前缀下。
	authHookPath = "/index/hook/"
	// 容器访问宿主机有额外建连开销，两端均留四秒等待正常请求。
	authTimeout = "4"
)

type authResponse struct {
	Status    int
	Reason    string
	CSeq      string
	Challenge string
}

type authCall struct {
	Method string
	Path   string
	Body   map[string]any
}

type authTrace struct {
	Responses []authResponse
	Closed    bool
	Hooks     []authCall
}

// TestRTSP_auth 记录原始会话，组件回放独立运行，避免会话尚未接入时一并跳过。
func TestRTSP_auth(t *testing.T) {
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	record, err := harness.RecordingEnabled(target)
	if err != nil {
		t.Fatal(err)
	}
	if target == harness.TargetGo {
		t.Run("replay", replayAuthCases)
	}
	t.Run("session", func(t *testing.T) {
		harness.PendingGo(t, "ZLM-31", "接入 RTSP 会话鉴权和 Hook 互斥后删除本行，运行原始 DESCRIBE 交换")
		for _, group := range []struct {
			name, basic string
			cases       []authCase
		}{
			{"digest", "0", digestCases()}, {"basic", "1", basicCases()},
		} {
			t.Run(group.name, func(t *testing.T) {
				h := harness.StartHookServer(t)
				addr := authServer(t, h, group.basic)
				for _, c := range group.cases {
					t.Run(c.name, func(t *testing.T) {
						c.setReplies(h, false)
						start := len(h.Records())
						got := c.exchange(t, addr)
						got.Hooks = authCalls(t, h.Records()[start:])
						checkAuthGolden(t, c.name, got, record)
					})
				}
			})
		}
	})
}

// authServer 只启用三个相关 Hook，禁用重试，让错误应答对应到唯一一次请求。
func authServer(t *testing.T, h *harness.HookServer, basic string) string {
	srv := harness.StartServer(t, harness.StartOptions{
		Hook: h, HookNames: []string{"on_rtsp_realm", "on_rtsp_auth", "on_play"},
		ExtraOverlays: []harness.ConfigOverlay{
			{Section: "rtsp", Key: "authBasic", Value: basic},
			{Section: "general", Key: "maxStreamWaitMS", Value: "100"},
			{Section: "hook", Key: "retry", Value: "0"},
			{Section: "hook", Key: "timeoutSec", Value: authTimeout},
		},
	})
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(srv.Ports().RTSP))
}

// setReplies 两端使用相同的本地应答，覆盖正常、超时、拒绝和无法解析的内容。
func (c authCase) setReplies(h *harness.HookServer, replay bool) {
	headers := []harness.Header{{Name: "Content-Type", Value: "application/json"}}
	// 单独回放时没有伴随测试结束退出的服务进程，显式关闭 HTTP 连接，避免等空闲超时。
	if replay {
		headers = append(headers, harness.Header{Name: "Connection", Value: "close"})
	}
	h.SetHandler(authHookPath+"on_rtsp_realm", harness.HookHandler{
		StatusCode: cmp.Or(c.realmStatus, 200), Headers: headers, Body: []byte(cmp.Or(c.realmBody, realmOK)), Delay: c.realmDelay,
	})
	h.SetHandler(authHookPath+"on_rtsp_auth", harness.HookHandler{
		StatusCode: 200, Headers: headers, Body: []byte(cmp.Or(c.authBody, passwordOK)), Delay: c.authDelay,
	})
	h.SetHandler(authHookPath+"on_play", harness.HookHandler{StatusCode: 200, Headers: headers, Body: []byte(`{"code":0}`)})
}

// exchange 用同一连接上的重试确认首个挑战后仍可用，末尾单独检查服务端是否断开。
func (c authCase) exchange(t *testing.T, addr string) authTrace {
	client, err := rtspwire.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = client.Close() // 尽力清理：释放测试使用的 RTSP 连接
	}()
	uri := "rtsp://" + addr + authPath
	var trace authTrace
	var nonce string
	if !c.direct {
		first, n := authDescribe(t, client, uri, 1, "")
		trace.Responses = append(trace.Responses, first)
		nonce = n
		if c.header != "" && first.Status != 401 {
			t.Fatalf("首次请求未收到挑战，实际为 %+v", first)
		}
	}
	if c.header != "" {
		last, n := authDescribe(t, client, uri, len(trace.Responses)+1, c.authorization(nonce, uri))
		if nonce != "" && n == nonce {
			t.Fatal("再次挑战仍使用同一个 nonce")
		}
		trace.Responses = append(trace.Responses, last)
	}
	trace.Closed = client.IsClosed(authWait)
	return trace
}

// authDescribe 只接受明确的拒绝或通过后缺流，保留挑战原文，只替换每次生成的随机串。
func authDescribe(t *testing.T, c *rtspwire.Client, uri string, seq int, header string) (authResponse, string) {
	var headers [][2]string
	if header != "" {
		headers = append(headers, [2]string{"Authorization", header})
	}
	if err := c.Write(rtspwire.Request("DESCRIBE", uri, seq, headers, "")); err != nil {
		t.Fatal(err)
	}
	r, err := c.ReadResponse(authWait)
	if err != nil {
		t.Fatal(err)
	}
	cseq, ok := r.Header("CSeq")
	if !ok || cseq != strconv.Itoa(seq) || r.Version != "RTSP/1.0" {
		t.Fatalf("响应版本或序号不对：%+v", r)
	}
	challenge, has := r.Header("WWW-Authenticate")
	if (r.Status != 401 && r.Status != 404) || has != (r.Status == 401) {
		t.Fatalf("无法判定鉴权结果：%+v", r)
	}
	var nonce string
	if strings.HasPrefix(challenge, "Digest ") {
		match := regexp.MustCompile(`nonce="([a-zA-Z0-9]{32})"$`).FindStringSubmatch(challenge)
		if match == nil {
			t.Fatalf("nonce 不符合预期：%q", challenge)
		}
		nonce = match[1]
		challenge = strings.Replace(challenge, nonce, "<nonce>", 1)
	}
	return authResponse{r.Status, r.Reason, cseq, challenge}, nonce
}

// authCalls 保留原始请求顺序和完整字段。容器网关 IP、随机端口、会话 ID 和进程级序号
// 随环境改变，先核对类型、同会话一致性和相邻序号，再替换连接信息并把序号换成相对值。
func authCalls(t *testing.T, records []harness.HookCall) []authCall {
	var calls []authCall
	var first map[string]any
	for i, r := range records {
		var body map[string]any
		if err := json.Unmarshal(r.Body, &body); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = body
		}
		ip, _ := body["ip"].(string)
		port, _ := body["port"].(float64)
		id, _ := body["id"].(string)
		index, ok := body["hook_index"].(float64)
		if net.ParseIP(ip) == nil || port < 1 || port > 65535 || port != float64(int(port)) || id == "" || !ok || index < 0 || index != float64(int(index)) {
			t.Fatalf("Hook 连接或序号非法：%v", body)
		}
		if ip != first["ip"] || port != first["port"] || id != first["id"] || index != first["hook_index"].(float64)+float64(i) {
			t.Fatalf("Hook 不属于同一会话或序号不连续：%v", body)
		}
		calls = append(calls, authCall{r.Method, r.Target, body})
	}
	for i, c := range calls {
		c.Body["ip"], c.Body["port"], c.Body["id"], c.Body["hook_index"] = "<ip>", float64(0), "<session>", float64(i)
	}
	return calls
}

// checkAuthGolden 用确定的键顺序写入官方实测结果，非录制模式逐字节核对。
func checkAuthGolden(t *testing.T, name string, got authTrace, record bool) {
	path := harness.GoldenPath(t, "rtsp/auth", name)
	raw, err := json.Marshal(got, json.Deterministic(true), jsontext.WithIndent("  "))
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	if record {
		if len(got.Hooks) == 0 || !got.Closed {
			t.Fatalf("交换不完整：%+v", got)
		}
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
		t.Fatal(err)
	}
	if !bytes.Equal(want, raw) {
		t.Fatalf("与金样 %s 不一致，实际为 %s", path, raw)
	}
}
