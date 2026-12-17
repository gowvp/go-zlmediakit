package conformance

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestEnv_getApiList 录制 getApiList 的完整 HTTP 观测并与金样比对。
func TestEnv_getApiList(t *testing.T) {
	harness.PendingGo(t, "ZLM-57", "实现 getApiList 后删除本行")
	c := harness.NewCase(t, harness.CaseOptions{})
	c.HTTP(apiReq("getApiList"), apiCommonRules()...)
}

// TestEnv_version 比对 version API 的响应头与 jsoncpp 风格正文。
func TestEnv_version(t *testing.T) {
	harness.PendingGo(t, "ZLM-57", "实现 version 后删除本行")
	c := harness.NewCase(t, harness.CaseOptions{})
	c.HTTP(apiReq("version"), apiCommonRules()...)
}

// TestEnv_getServerConfig 比对注入端口与 mediaServerId 等配置项回显。
func TestEnv_getServerConfig(t *testing.T) {
	harness.PendingGo(t, "ZLM-57", "实现 getServerConfig 后删除本行")
	c := harness.NewCase(t, harness.CaseOptions{})
	rules := append(apiCommonRules(), serverConfigRules()...)
	rules = append(rules, hookConfigRules(t)...)
	c.HTTP(apiReq("getServerConfig"), rules...)
}

// TestEnv_getThreadsLoad 比对固定 -t 4 下的线程负载条目与抖动字段 Shape。
func TestEnv_getThreadsLoad(t *testing.T) {
	harness.PendingGo(t, "ZLM-57", "实现 getThreadsLoad 后删除本行")
	c := harness.NewCase(t, harness.CaseOptions{})
	rules := append(apiCommonRules(), threadsLoadRules()...)
	c.HTTP(apiReq("getThreadsLoad"), rules...)
}

// TestEnv_getStatistic 比对统计 JSON 并对易变计数做 Shape 规范化。
func TestEnv_getStatistic(t *testing.T) {
	harness.PendingGo(t, "ZLM-57", "实现 getStatistic 后删除本行")
	c := harness.NewCase(t, harness.CaseOptions{})
	rules := append(apiCommonRules(), statisticRules()...)
	c.HTTP(apiReq("getStatistic"), rules...)
}

// TestEnv_wrongSecret 比对错误 secret 时的 -100 响应与随机 cookie Shape。
func TestEnv_wrongSecret(t *testing.T) {
	harness.PendingGo(t, "ZLM-57", "实现鉴权错误响应后删除本行")
	c := harness.NewCase(t, harness.CaseOptions{})
	req := harness.Request{
		Method:  "GET",
		Target:  "/index/api/getServerConfig?secret=invalid-secret",
		Headers: []harness.Header{{Name: "Host", Value: "{{host}}"}},
	}
	rules := append(apiCommonRules(), wrongSecretRules()...)
	c.HTTP(req, rules...)
}
