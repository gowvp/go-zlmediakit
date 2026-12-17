package harness

import (
	"testing"
)

// unloginCookieRules 是 conformance/env_rules.go 里 apiCommonRules 的两条 Set-Cookie 规则的副本：
// 这里用真实的头值检验规则引擎对它们的行为；规则本身对不对，最终由官方版录制和比对三次来证明。
func unloginCookieRules() []Rule {
	return []Rule{
		{In: InHeader("Set-Cookie"), Regex: `^ZLM_UNLOGIN=([^;]*);`, Shape: `[a-f0-9]{32}`, Tag: "cookie", Reason: "随机 cookie"},
		{In: InHeader("Set-Cookie"), Regex: `;expires=([^;]*);path=/$`, Shape: HTTPDateShape, Tag: "date", Reason: "当前时间加 60 秒"},
	}
}

// unloginCookieValue 是官方版未登录响应里 Set-Cookie 头的形状：cookie 名、32 位小写十六进制、过期时间、路径。
const unloginCookieValue = "ZLM_UNLOGIN=0123456789abcdef0123456789abcdef;expires=Thu, Dec 17 2026 13:45:00 GMT;path=/"

// unloginCookieCases 覆盖结构完全正确的头，以及每一处结构被破坏时必须被发现的情形。
var unloginCookieCases = []struct {
	name    string
	value   string
	want    string
	wantErr string
}{
	{name: "结构正确", value: unloginCookieValue, want: "ZLM_UNLOGIN=<ignored:cookie>;expires=<ignored:date>;path=/"},
	{
		name: "日期是一位数的日", value: "ZLM_UNLOGIN=0123456789abcdef0123456789abcdef;expires=Fri, Jan 02 2026 03:04:05 GMT;path=/",
		want: "ZLM_UNLOGIN=<ignored:cookie>;expires=<ignored:date>;path=/",
	},
	{
		name: "path后面多了属性", value: "ZLM_UNLOGIN=0123456789abcdef0123456789abcdef;expires=Thu, Dec 17 2026 13:45:00 GMT;path=/;HttpOnly",
		wantErr: `规则 #2（InHeader("Set-Cookie")）没有命中任何头（规则原因: 当前时间加 60 秒）`,
	},
	{
		name: "path是子路径", value: "ZLM_UNLOGIN=0123456789abcdef0123456789abcdef;expires=Thu, Dec 17 2026 13:45:00 GMT;path=/xx",
		wantErr: `规则 #2（InHeader("Set-Cookie")）没有命中任何头（规则原因: 当前时间加 60 秒）`,
	},
	{
		name: "cookie名不对", value: "ZLM_LOGINED=0123456789abcdef0123456789abcdef;expires=Thu, Dec 17 2026 13:45:00 GMT;path=/",
		wantErr: `规则 #1（InHeader("Set-Cookie")）没有命中任何头（规则原因: 随机 cookie）`,
	},
	{
		name: "cookie值是大写", value: "ZLM_UNLOGIN=0123456789ABCDEF0123456789ABCDEF;expires=Thu, Dec 17 2026 13:45:00 GMT;path=/",
		wantErr: `规则 #1（InHeader("Set-Cookie")）: 正则 "^ZLM_UNLOGIN=([^;]*);" 匹配到的值: 实际 "0123456789ABCDEF0123456789ABCDEF" 不匹配 Shape "[a-f0-9]{32}"（规则原因: 随机 cookie）`,
	},
	{
		name: "cookie值长度不对", value: "ZLM_UNLOGIN=0123;expires=Thu, Dec 17 2026 13:45:00 GMT;path=/",
		wantErr: `规则 #1（InHeader("Set-Cookie")）: 正则 "^ZLM_UNLOGIN=([^;]*);" 匹配到的值: 实际 "0123" 不匹配 Shape "[a-f0-9]{32}"（规则原因: 随机 cookie）`,
	},
	{
		name: "过期时间不是日期", value: "ZLM_UNLOGIN=0123456789abcdef0123456789abcdef;expires=tomorrow;path=/",
		wantErr: `规则 #2（InHeader("Set-Cookie")）: 正则 ";expires=([^;]*);path=/$" 匹配到的值: 实际 "tomorrow" 不匹配 Shape "` + HTTPDateShape + `"（规则原因: 当前时间加 60 秒）`,
	},
}

// TestApplyHeaderRules_unloginCookie 两条 Set-Cookie 规则在金样里留下完整结构，
// 随机值和时间被规范化，cookie 名、属性、路径、值的格式被破坏时都会被发现。
func TestApplyHeaderRules_unloginCookie(t *testing.T) {
	rules := mustCompile(t, unloginCookieRules()...)
	for _, tc := range unloginCookieCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := applyHeaderRules([]Header{{"Set-Cookie", tc.value}}, rules, testVars())
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("错误文本不符\n期望: %s\n实际: %v", tc.wantErr, err)
				}
				return
			}
			if err != nil || len(got) != 1 || got[0].Value != tc.want {
				t.Fatalf("期望 %q，实际 %+v（%v）", tc.want, got, err)
			}
		})
	}
}
