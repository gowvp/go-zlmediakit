package conformance

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestEnv_getApiList 录制 getApiList 的完整 HTTP 观测并与金样比对。
func TestEnv_getApiList(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{})
	c.HTTP(apiReq("getApiList"), apiCommonRules()...)
}

// TestEnv_version 比对 version API 的响应头与 jsoncpp 风格正文。
func TestEnv_version(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{})
	c.HTTP(apiReq("version"), apiCommonRules()...)
}

// TestEnv_getServerConfig 比对注入端口与 mediaServerId 等配置项回显。
func TestEnv_getServerConfig(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{})
	rules := append(apiCommonRules(), serverConfigRules()...)
	rules = append(rules, hookConfigRules(t)...)
	rules = append(rules, ignoredNumberBodyLengthRule("hook.on_server_started 里的主机名：官方版在容器里是 host.docker.internal，Go 版在宿主机上是 127.0.0.1"))
	c.HTTP(apiReq("getServerConfig"), rules...)
}

// TestEnv_getThreadsLoad 比对固定 -t 4 下的线程负载条目与抖动字段 Shape。
func TestEnv_getThreadsLoad(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{})
	rules := append(apiCommonRules(), threadsLoadRules()...)
	c.HTTP(apiReq("getThreadsLoad"), rules...)
}

// TestEnv_getStatistic 比对统计 JSON 并对易变计数做 Shape 规范化。
func TestEnv_getStatistic(t *testing.T) {
	harness.PendingGo(t, "ZLM-18", "官方版的 UdpServer 计数来自 RTP 代理、WebRTC 等 UDP 监听（金样 13 个）；RTP 代理部分已由 ZLM-37 实现，WebRTC 卡实现 UDP 监听后，UdpServer 与官方版一致时删除本行")
	c := harness.NewCase(t, harness.CaseOptions{})
	rules := append(apiCommonRules(), statisticRules()...)
	c.HTTP(apiReq("getStatistic"), rules...)
}

// TestEnv_wrongSecret 比对错误 secret 时的 -100 响应与随机 cookie Shape。
func TestEnv_wrongSecret(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{})
	req := harness.Request{
		Method:  "GET",
		Target:  "/index/api/getServerConfig?secret=invalid-secret",
		Headers: []harness.Header{{Name: "Host", Value: "{{host}}"}},
	}
	rules := append(apiCommonRules(), wrongSecretRules()...)
	c.HTTP(req, rules...)
}
