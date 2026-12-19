package scenarios

import (
	"strconv"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// 找不到流用例用到的固定取值。
const (
	// hookNotFoundPath 是 on_stream_not_found Hook 在接收器上的路径。
	hookNotFoundPath = "/index/hook/on_stream_not_found"

	// notFoundWait 是这一组把 general.maxStreamWaitMS 改成的毫秒数：播放一路不存在的流，Hook 没有要求关闭时，
	// 服务端要等满这么久才回“流不存在”；要明显大于 notFoundEarly，才能分清是提前关闭还是等满。
	notFoundWait = 4000

	// notFoundEarly 是“提前关闭”的判定线：播放端在这个时长内就收到“流不存在”，说明服务端没有等满 notFoundWait。
	notFoundEarly = 3000 * time.Millisecond
)

// notFoundCase 是一个“播放一路不存在的流”的用例：先给 on_stream_not_found 装上应答脚本，再播放 stream。
type notFoundCase struct {
	name   string
	stream string
	reply  *harness.HookHandler
}

// toCase 把找不到流用例包成 rtmpCase。结果文档里有播放会话、播放端是否提前收到“流不存在”，
// 以及这次用例期间 Hook 收到的请求里与 RTMP 会话相关的字段。
func (n notFoundCase) toCase(h *harness.HookServer) rtmpCase {
	return rtmpCase{name: n.name, run: func(e *w.Env) (any, error) {
		h.SetHandler(hookNotFoundPath, *n.reply)
		from := len(h.Records())
		start := time.Now()
		p, err := startPlayer(e, n.stream)
		if err != nil {
			return nil, err
		}
		elapsed := time.Since(start)
		if err := p.Err(); err != nil {
			return nil, err
		}
		return map[string]any{
			"player":       p.Result(),
			"closed_early": elapsed < notFoundEarly,
			"hooks":        hookFields(h.Records()[from:]),
		}, nil
	}}
}

// notFoundCases 是播放一路不存在的流时 on_stream_not_found 的表现：请求里带的会话字段、
// 应答里 close 的各种写法（真假、数字、字符串、空值、数组，以及缺少 code 或 code 不为 0 时 close 不生效）、
// 应答不是 JSON、HTTP 失败、应答太慢，以及请求地址带 edge=1（边缘节点回源）时不发 Hook 直接关闭。
func notFoundCases(h *harness.HookServer) []rtmpCase {
	closeBody := func(v string) *harness.HookHandler { return hookReply(200, `{"code":0,"close":`+v+`}`) }
	slowClose := func(d time.Duration) *harness.HookHandler {
		hh := *closeBody("true")
		hh.Delay = d
		return &hh
	}
	cases := []notFoundCase{
		{"NF/hook_ok_no_close", "nf_ok", hookOK()},
		{"NF/close_true", "nf_close_true", closeBody("true")},
		{"NF/close_false", "nf_close_false", closeBody("false")},
		{"NF/close_int_1", "nf_close_int1", closeBody("1")},
		{"NF/close_int_0", "nf_close_int0", closeBody("0")},
		{"NF/close_float_half", "nf_close_float", closeBody("0.5")},
		{"NF/close_string_true", "nf_close_str", closeBody(`"true"`)},
		{"NF/close_null", "nf_close_null", closeBody("null")},
		{"NF/close_array", "nf_close_arr", closeBody("[true]")},
		{"NF/close_without_code", "nf_no_code", hookReply(200, `{"close":true}`)},
		{"NF/close_with_code_error", "nf_close_err", hookReply(200, `{"code":-1,"msg":"x","close":true}`)},
		{"NF/body_not_json", "nf_not_json", hookReply(200, `close`)},
		{"NF/body_json_array", "nf_json_arr", hookReply(200, `[true]`)},
		{"NF/http_500_with_close", "nf_500", hookReply(500, `{"code":0,"close":true}`)},
		{"NF/slow_reply_close", "nf_slow", slowClose(hookSlowDelay)},
		{"NF/timeout_reply_close", "nf_timeout", slowClose(hookTooSlowDelay)},
		{"NF/params_reach_hook", "nf_params?token=abc&x=1", closeBody("true")},
		{"NF/edge_param_closes_without_hook", "nf_edge?edge=1", hookOK()},
	}
	var out []rtmpCase
	for _, c := range cases {
		out = append(out, c.toCase(h))
	}
	return out
}

// NotFoundGroups 返回找不到流用例组：只在黑盒里对官方版和 Go 版各跑一遍，比对同一份金样。
func NotFoundGroups() []RTMPGroup {
	return []RTMPGroup{{
		Name: "TestRTMP_notFound",
		Start: harness.StartOptions{ExtraOverlays: overlays(
			"general", "maxStreamWaitMS", strconv.Itoa(notFoundWait),
			"hook", "timeoutSec", strconv.Itoa(hookTimeoutSec),
			"hook", "retry", "0",
		)},
		Hooks: []string{"on_stream_not_found"},
		Run: func(c *harness.Case, h *harness.HookServer) {
			runCases(c, notFoundCases(h), maskServerName())
		},
	}}
}
