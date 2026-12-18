package conformance

import (
	"fmt"
	"slices"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/tools/apidiff"
)

// 本文件把 api-diff 规格表里的「标志」和「命名规则集」翻译成对照测试台的规则：
// 规格表只写规则集的名字（见 testdata/apidiff/params.json 的 rules 字段），规则本身都在这里，
// 每条规则的 Reason 写明为什么这里允许随运行变化。

// apiDiffRuleSets 是规格表里 rules 字段允许写的规则集名字，按字母序排列，供校验和错误提示使用。
var apiDiffRuleSets = []string{"login_cookie", "rtp_port", "server_config", "statistic", "threads_load", "webrtc_location"}

// apiDiffRules 汇总一条用例要用的全部规则：
//   - 用例标了 SetCookie 就加 Set-Cookie 规则，标了 CookieBody 就加体里随机 cookie 的规则；这两类是鉴权失败的 -100 响应，
//     一定带随机 cookie，规则必须命中，没命中说明响应和规格表对这个接口的认识不一致，用例直接失败；
//   - 用例标了 MaybeCookie（通过鉴权后执行处理体）就加允许不命中的 Set-Cookie 规则：官方版只有处理体正常结束时才随响应发出
//     这个头，处理体抛出错误时没有，因接口和请求而异；没命中时原文保留，和金样里的占位符对不上照样会报出差异；
//   - 会执行处理体的用例再加接口登记的命名规则集，规则集里的规则都允许不命中（同一个接口的不同请求，
//     有的成功有的失败，失败的响应里没有随机字段）。
func apiDiffRules(api apidiff.API, c apidiff.Case) ([]harness.Rule, error) {
	var rules []harness.Rule
	if c.SetCookie {
		rules = append(rules, apiCommonRules()...)
	}
	if c.CookieBody {
		rules = append(rules, wrongSecretRules()...)
	}
	if c.MaybeCookie {
		rules = append(rules, optionalRules(apiCommonRules())...)
	}
	if !c.Executes {
		return rules, nil
	}
	for _, name := range api.Rules {
		set, ok := apiDiffRuleSet(name)
		if !ok {
			return nil, fmt.Errorf("接口 %s 登记了不存在的规则集 %q，可选 %v", api.Name, name, apiDiffRuleSets)
		}
		rules = append(rules, set...)
	}
	return rules, nil
}

// apiDiffRuleSet 返回一个命名规则集；名字不认识返回 false。返回的规则都已标为允许不命中。
func apiDiffRuleSet(name string) ([]harness.Rule, bool) {
	var rules []harness.Rule
	switch name {
	case "login_cookie":
		rules = loginCookieRules()
	case "rtp_port":
		rules = rtpPortRules()
	case "server_config":
		rules = apiDiffServerConfigRules()
	case "statistic":
		rules = statisticRules()
	case "threads_load":
		rules = threadsLoadRules()
	case "webrtc_location":
		rules = webrtcLocationRules()
	default:
		return nil, false
	}
	return optionalRules(rules), true
}

// optionalRules 把一组规则全部标为允许不命中，返回新切片，不改原切片。
func optionalRules(rules []harness.Rule) []harness.Rule {
	out := slices.Clone(rules)
	for i := range out {
		out[i].Optional = true
	}
	return out
}

// loginCookieRules 用于 login、logout：这两个接口不检查 secret，但会下发登录前的随机 cookie，
// 响应头 Set-Cookie 和响应体的 cookie 字段都带同一个随机值；缺必填参数时先报错，没有 cookie。
func loginCookieRules() []harness.Rule {
	return append(apiCommonRules(), wrongSecretRules()...)
}

// rtpPortRules 用于 openRtpServer 系列：port 传 0 时由服务端从 rtp_proxy.port_range 里随机挑一个端口，每次不同。
func rtpPortRules() []harness.Rule {
	return []harness.Rule{{
		In: harness.InBody, Path: "port", Shape: `[0-9]+`, Tag: "rtp_port",
		Reason: "port 传 0 时服务端在端口范围里随机挑端口，只验证为数字",
	}}
}

// webrtcLocationRules 用于 whip、whep：响应的 Location 头指向 delete_webrtc，
// 带本服务的 host:port、随机的会话 id 和 32 位随机 token；协商失败时 id 和 token 为空。
func webrtcLocationRules() []harness.Rule {
	return []harness.Rule{
		{
			In: harness.InHeader("Location"), Regex: `^https?://([^/]*)/`, Equals: "{{host}}",
			Reason: "Location 里的 host:port 是请求的 Host 头，随测试台分配的端口变化",
		},
		{
			In: harness.InHeader("Location"), Regex: `[?&]id=([^&]*)`, Shape: `[A-Za-z0-9%]*`, Tag: "webrtc_id",
			Reason: "会话 id 由本机地址和计数编码而成，换一台机器、换一个容器就不同；协商失败时为空",
		},
		{
			In: harness.InHeader("Location"), Regex: `[?&]token=([^&]*)`, Shape: `[A-Za-z0-9]{32}|`, Tag: "webrtc_token",
			Reason: "删除会话用的 token 是 32 位随机串；协商失败时为空",
		},
	}
}

// serverConfigHookURLRegex 圈出 getServerConfig 回显的 hook.on_server_started 里的 host:port，路径部分留在体里逐字比对；
// 值为空（没配 Hook）或不是这个形状时不命中，整个体照原样比。
const serverConfigHookURLRegex = `"hook\.on_server_started" : "http://([^/"]*)/index/hook/on_server_started"`

// apiDiffServerConfigRules 用于 getServerConfig：端口等随测试台分配的键沿用 serverConfigRules 的变量写法；
// mediaServerId 改成只验证存在，因为外部服务（比如直接起的官方镜像）的 mediaServerId 是使用者自己配的，
// 不是测试台注入的；回显的 Hook 地址里的 host:port 是测试台的 Hook 监听端口，每次运行都不同，换成变量写法；
// 端口位数不同会让 Content-Length 不同，所以这个头只验证为数字。
func apiDiffServerConfigRules() []harness.Rule {
	rules := slices.DeleteFunc(serverConfigRules(), func(r harness.Rule) bool {
		return r.Path == `data[0]["general.mediaServerId"]`
	})
	rules = append(rules, harness.Rule{
		In: harness.InBody, Path: `data[0]["general.mediaServerId"]`, Shape: `.*`, Tag: "media_server_id",
		Reason: "外部服务的 mediaServerId 由使用者配置，不一定是测试台注入的值",
	}, harness.Rule{
		In: harness.InBody, Regex: serverConfigHookURLRegex, Equals: "{{hook.host}}",
		Reason: "回显的 Hook 地址里的 host:port 随测试台的 Hook 监听端口变化，路径部分仍逐字比对；没配 Hook 的外部服务不命中",
	})
	return append(rules, ignoredNumberBodyLengthRule("端口号、mediaServerId、Hook 地址"))
}
