package harness

import (
	"testing"
)

// strictHeaderMutations 是只在严格头口径下才算差异的变异：头的先后顺序、头名大小写。
// 默认口径下它们不是差异（ADR-017 第三条）。
func strictHeaderMutations() []mutation {
	return []mutation{
		{
			name: "http/响应头顺序不同", mutate: editResp("/not_exist_path", func(r *wireResponse) { r.Headers[0], r.Headers[1] = r.Headers[1], r.Headers[0] }),
			diff: lit(report(title1, "响应头 顺序不同: 期望 [Server Content-Type Connection Date Set-Cookie Set-Cookie Content-Length], 实际 [Content-Type Server Connection Date Set-Cookie Set-Cookie Content-Length]")),
		},
		{
			name: "http/响应头名称大小写不同", mutate: editResp("/not_exist_path", func(r *wireResponse) { r.Headers[0].Name = "server" }),
			diff: lit(report(title1, `响应头 名称大小写不同: 期望 "Server", 实际 "server"`)),
		},
		{
			name: "hook/请求头顺序不同", mutate: hookEdit(func(h *Request) { h.Headers[0], h.Headers[1] = h.Headers[1], h.Headers[0] }),
			diff: lit(report(title4, "请求头 顺序不同: 期望 [Host Accept Content-Type Content-Length], 实际 [Host Content-Type Accept Content-Length]")),
		},
	}
}

// TestCase_headerPolicyOnGolden 金样比对用同一套头口径：同一种变异，默认口径不报差异，
// 严格开关打开后报出和原来一模一样的差异文字。
func TestCase_headerPolicyOnGolden(t *testing.T) {
	for _, mu := range strictHeaderMutations() {
		t.Run(mu.name, func(t *testing.T) {
			golden := goldenPathIn(t.TempDir())
			if rec := execScenario(t, baselineModel(), golden, true); rec.rt.failed {
				t.Fatalf("基线录制失败: errs=%q fatals=%q", rec.rt.errs, rec.rt.fatals)
			}
			lenientModel := baselineModel()
			mu.mutate(lenientModel)
			if run := execScenario(t, lenientModel, golden, false); run.rt.failed {
				t.Fatalf("默认口径下不应失败: errs=%q fatals=%q", run.rt.errs, run.rt.fatals)
			}
			m := baselineModel()
			mu.mutate(m)
			w := newWorld(t, m, golden, false)
			w.c.env.strictHeaders = true
			w.rt.runGuarded(func() { scenario(w.c, m.opts) })
			w.rt.runGuarded(w.c.Finish)
			checkMutationResult(t, mu, scenarioRun{rt: w.rt, port: w.fake.ports.HTTP, hookPort: w.hook.Port()})
		})
	}
}
