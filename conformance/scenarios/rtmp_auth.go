package scenarios

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// 鉴权用例用到的固定取值。
const (
	// hookPublishPath 与 hookPlayPath 是推流、播放鉴权 Hook 在接收器上的路径。
	hookPublishPath = "/index/hook/on_publish"
	hookPlayPath    = "/index/hook/on_play"

	// hookTimeoutSec 是鉴权组把 hook.timeoutSec 改成的秒数：接收器故意拖得比它久，就能看到超时时服务端怎么回复。
	hookTimeoutSec = 2

	// hookSlowDelay 是“慢但没超时”的接收器延迟，要明显小于 hookTimeoutSec。
	hookSlowDelay = 600 * time.Millisecond

	// hookTooSlowDelay 是“超时”的接收器延迟，要明显大于 hookTimeoutSec。
	hookTooSlowDelay = 4 * time.Second

	// hookLongMsgLen 是超长错误信息的长度。
	hookLongMsgLen = 10000
)

// hookFieldNames 是从 Hook 请求体里摘出来写进金样的字段：它们都由 RTMP 会话从 connect 与 publish/play 命令里解析得到。
// 其余字段（客户端地址、连接 ID、服务器 ID 等）属于 Hook 模块，不在这里比对。
var hookFieldNames = []string{"app", "params", "schema", "stream", "vhost"}

// hookReply 生成一个返回 JSON 文本 body 的 Hook 应答脚本。
func hookReply(status int, body string) *harness.HookHandler {
	return &harness.HookHandler{
		StatusCode: status,
		Headers:    []harness.Header{{Name: "Content-Type", Value: "application/json"}},
		Body:       []byte(body),
	}
}

// hookOK 是放行的应答。
func hookOK() *harness.HookHandler { return hookReply(200, `{"code":0,"msg":"success"}`) }

// authCase 是一个鉴权用例：先给推流、播放两个 Hook 装上应答脚本，再执行 fn；
// 结果文档里除了会话，还有这次用例期间两个 Hook 收到的请求里与 RTMP 会话相关的字段。
type authCase struct {
	name    string
	publish *harness.HookHandler
	play    *harness.HookHandler
	run     func(e *w.Env, h *harness.HookServer) (roles, error)
}

// toCase 把鉴权用例包成 rtmpCase。
func (a authCase) toCase(h *harness.HookServer) rtmpCase {
	return rtmpCase{name: a.name, run: func(e *w.Env) (any, error) {
		h.SetHandler(hookPublishPath, *firstNonNil(a.publish, hookOK()))
		h.SetHandler(hookPlayPath, *firstNonNil(a.play, hookOK()))
		from := len(h.Records())
		rs, err := a.run(e, h)
		if err != nil {
			return nil, err
		}
		out := map[string]any{}
		for role, s := range rs {
			if err := s.Err(); err != nil {
				return nil, fmt.Errorf("角色 %s: %w", role, err)
			}
			out[role] = s.Result()
		}
		out["hooks"] = hookFields(h.Records()[from:])
		return out, nil
	}}
}

// firstNonNil 返回第一个非空的应答脚本。
func firstNonNil(a, b *harness.HookHandler) *harness.HookHandler {
	if a != nil {
		return a
	}
	return b
}

// hookFields 把收到的 Hook 请求整理成“路径加 RTMP 会话相关字段”的列表。
func hookFields(calls []harness.HookCall) []map[string]any {
	out := []map[string]any{}
	for _, c := range calls {
		var body map[string]any
		item := map[string]any{"path": c.Path()}
		if err := json.Unmarshal(c.Body, &body); err != nil {
			item["body_error"] = err.Error()
		} else {
			fields := map[string]any{}
			for _, k := range hookFieldNames {
				fields[k] = body[k]
			}
			item["fields"] = fields
		}
		out = append(out, item)
	}
	return out
}

// publishOnly 返回只做一次推流的鉴权用例体：流名由参数给出。
func publishOnly(stream string) func(e *w.Env, h *harness.HookServer) (roles, error) {
	return func(e *w.Env, _ *harness.HookServer) (roles, error) {
		s, err := startPublisher(e, stream)
		return roles{"publisher": s}, err
	}
}

// publishAuthCases 是推流鉴权：接收器放行、拒绝、给出各种怪应答时服务端回给推流端的状态。
func publishAuthCases(h *harness.HookServer) []rtmpCase {
	bad := func(label, body string) authCase {
		return authCase{name: "AU/publish_" + label, publish: hookReply(200, body), run: publishOnly("au_" + label)}
	}
	long := strings.Repeat("长", hookLongMsgLen)
	cases := []authCase{
		{name: "AU/publish_allowed", run: publishOnly("au_allowed")},
		bad("rejected_code_minus1", `{"code":-1,"msg":"denied by test"}`),
		bad("rejected_code_1", `{"code":1,"msg":"nope"}`),
		bad("rejected_no_msg", `{"code":-1}`),
		bad("rejected_chinese_msg", `{"code":-1,"msg":"拒绝：中文\"引号\""}`),
		bad("rejected_long_msg", `{"code":-1,"msg":"`+long+`"}`),
		bad("code_string", `{"code":"0","msg":"success"}`),
		bad("code_float", `{"code":0.5,"msg":"x"}`),
		bad("code_null", `{"code":null,"msg":"x"}`),
		bad("code_missing", `{"msg":"x"}`),
		bad("body_empty_object", `{}`),
		bad("body_not_json", `not json at all`),
		bad("body_empty", ``),
		bad("body_json_array", `[0]`),
		bad("body_json_number", `0`),
		bad("body_truncated_json", `{"code":0,`),
		bad("allowed_with_extra_fields", `{"code":0,"msg":"success","enable_hls":true,"continue_push_ms":0,"x":[1]}`),
		{name: "AU/publish_http_500", publish: hookReply(500, `{"code":0}`), run: publishOnly("au_500")},
		{name: "AU/publish_http_404", publish: hookReply(404, ``), run: publishOnly("au_404")},
		{name: "AU/publish_http_204_empty", publish: hookReply(204, ``), run: publishOnly("au_204")},
		{name: "AU/publish_slow_reply_ok", publish: slowHook(hookSlowDelay), run: publishOnly("au_slow")},
		{name: "AU/publish_timeout", publish: slowHook(hookTooSlowDelay), run: publishOnly("au_timeout")},
		{name: "AU/publish_params_reach_hook", run: publishOnly("au_params?token=abc&x=1")},
		{name: "AU/publish_mp4_prefix_reaches_hook", run: publishOnly("mp4:au_mp4")},
		{name: "AU/publish_empty_name_no_hook", run: publishOnly("")},
	}
	var out []rtmpCase
	for _, c := range cases {
		out = append(out, c.toCase(h))
	}
	return out
}

// slowHook 返回延迟 d 之后再放行的应答脚本。
func slowHook(d time.Duration) *harness.HookHandler {
	hh := *hookOK()
	hh.Delay = d
	return &hh
}

// playAuthCases 是播放鉴权：放行、拒绝、接收器异常，以及鉴权通过后流不存在的表现。
func playAuthCases(h *harness.HookServer) []rtmpCase {
	playOnly := func(stream string, publishFirst bool) func(e *w.Env, h *harness.HookServer) (roles, error) {
		return func(e *w.Env, _ *harness.HookServer) (roles, error) {
			rs := roles{}
			if publishFirst {
				a, err := startPublisher(e, stream)
				if err != nil {
					return nil, err
				}
				pushMedia(a, "media")
				rs["publisher"] = a
			}
			p, err := startPlayer(e, stream)
			rs["player"] = p
			return rs, err
		}
	}
	cases := []authCase{
		{name: "AU/play_allowed", run: playOnly("au_play_ok", true)},
		{name: "AU/play_rejected", play: hookReply(200, `{"code":-1,"msg":"play denied"}`), run: playOnly("au_play_no", true)},
		{name: "AU/play_rejected_stream_missing", play: hookReply(200, `{"code":-1,"msg":"play denied"}`), run: playOnly("au_play_missing", false)},
		{name: "AU/play_allowed_stream_missing", run: playOnly("au_play_missing2", false)},
		{name: "AU/play_http_500", play: hookReply(500, ``), run: playOnly("au_play_500", true)},
		{name: "AU/play_body_not_json", play: hookReply(200, `oops`), run: playOnly("au_play_bad", true)},
		{name: "AU/play_timeout", play: slowHook(hookTooSlowDelay), run: playOnly("au_play_timeout", true)},
		{name: "AU/play_params_reach_hook", run: playOnly("au_play_params?token=abc", true)},
	}
	var out []rtmpCase
	for _, c := range cases {
		out = append(out, c.toCase(h))
	}
	return out
}

// authCases 汇总鉴权用例。
func authCases(h *harness.HookServer) []rtmpCase {
	return append(publishAuthCases(h), playAuthCases(h)...)
}
