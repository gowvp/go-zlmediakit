package conformance

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// recordAPIs 是录制类里「先查 secret，再查 type、vhost、app、stream 四个必填参数」的三个接口。
var recordAPIs = []string{"startRecord", "stopRecord", "isRecording"}

// recordGet 构造一条带 Host 头的 GET 请求。
func recordGet(target string) harness.Request {
	return harness.Request{Method: "GET", Target: target, Headers: []harness.Header{{Name: "Host", Value: "{{host}}"}}}
}

// TestRecordAPI_required startRecord、stopRecord、isRecording 的鉴权和必填参数：
// 先查 secret，再按 type、vhost、app、stream 的顺序报第一个缺失的参数；全部齐了再去找流，找不到回 -500。
// 每个必填参数缺失各一例，空串也算缺失。
func TestRecordAPI_required(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestRecordAPI_required"})
	rules := snapParamsRules()
	full := "type=1&vhost=__defaultVhost__&app=a&stream=s"
	for _, api := range recordAPIs {
		base := "/index/api/" + api
		for _, target := range []string{
			base,
			base + "?secret=wrong&" + full,
			base + "?secret={{secret}}",
			base + "?secret={{secret}}&vhost=__defaultVhost__&app=a&stream=s",
			base + "?secret={{secret}}&type=1&app=a&stream=s",
			base + "?secret={{secret}}&type=1&vhost=__defaultVhost__&stream=s",
			base + "?secret={{secret}}&type=1&vhost=__defaultVhost__&app=a",
			base + "?secret={{secret}}&type=&vhost=__defaultVhost__&app=a&stream=s",
			base + "?secret={{secret}}&type=1&vhost=&app=a&stream=s",
			base + "?secret={{secret}}&" + full,
		} {
			c.HTTP(recordGet(target), rules...)
		}
		form := "application/x-www-form-urlencoded"
		c.HTTP(snapFormRequest(base, form, "secret={{secret}}&"+full), rules...)
		c.HTTP(snapFormRequest(base, "application/json", `{"secret":"{{secret}}","type":1,"vhost":"__defaultVhost__","app":"a","stream":"s"}`), rules...)
	}
}

// TestRecordAPI_badType type 取值非法时：流不存在，先回 -500 找不到流；类型的解析发生在找到流之后，
// 所以这里只能观察到「流不存在」；非整数的 type 在找到流之前不会被解析。
func TestRecordAPI_badType(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestRecordAPI_badType"})
	rules := snapParamsRules()
	for _, api := range recordAPIs {
		for _, typ := range []string{"abc", "-1", "5", "99", "1.5", "0", "%E4%B8%AD%E6%96%87", "99999999999999999999"} {
			c.HTTP(recordGet("/index/api/"+api+"?secret={{secret}}&type="+typ+"&vhost=__defaultVhost__&app=a&stream=s"), rules...)
		}
	}
}

// TestRecordAPI_task startRecordTask 的鉴权和必填参数：vhost、app、stream、path、back_ms、forward_ms 六个必填参数按序检查，
// 全部齐了再去找流，找不到回 -500。
func TestRecordAPI_task(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestRecordAPI_task"})
	rules := snapParamsRules()
	const base = "/index/api/startRecordTask"
	full := "vhost=__defaultVhost__&app=a&stream=s&path=p&back_ms=1&forward_ms=1"
	targets := []string{
		base,
		base + "?secret=wrong&" + full,
		base + "?secret={{secret}}",
		base + "?secret={{secret}}&app=a&stream=s&path=p&back_ms=1&forward_ms=1",
		base + "?secret={{secret}}&vhost=__defaultVhost__&stream=s&path=p&back_ms=1&forward_ms=1",
		base + "?secret={{secret}}&vhost=__defaultVhost__&app=a&path=p&back_ms=1&forward_ms=1",
		base + "?secret={{secret}}&vhost=__defaultVhost__&app=a&stream=s&back_ms=1&forward_ms=1",
		base + "?secret={{secret}}&vhost=__defaultVhost__&app=a&stream=s&path=p&forward_ms=1",
		base + "?secret={{secret}}&vhost=__defaultVhost__&app=a&stream=s&path=p&back_ms=1",
		base + "?secret={{secret}}&" + full,
	}
	for _, target := range targets {
		c.HTTP(recordGet(target), rules...)
	}
}

// TestRecordAPI_delete deleteRecordDirectory 的鉴权、必填参数（vhost、app、stream）和目标不存在时的结果：
// 响应里带拼出来的路径 path，code 是删除结果（不存在的目标为 -1）。
// path 以服务自己的录制根目录开头，两个服务的根目录不同，用规则规范化前缀，保留相对部分逐字比对。
func TestRecordAPI_delete(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestRecordAPI_delete"})
	rules := append(snapParamsRules(), recordPathRule(), ignoredNumberBodyLengthRule("根目录长度因环境而异"))
	const base = "/index/api/deleteRecordDirectory"
	for _, target := range []string{
		base,
		base + "?secret=wrong&vhost=v&app=a&stream=s",
		base + "?secret={{secret}}",
		base + "?secret={{secret}}&app=a&stream=s",
		base + "?secret={{secret}}&vhost=v&stream=s",
		base + "?secret={{secret}}&vhost=v&app=a",
		base + "?secret={{secret}}&vhost=v&app=a&stream=s",
		base + "?secret={{secret}}&vhost=v&app=a&stream=s&period=2024-01-01",
		base + "?secret={{secret}}&vhost=v&app=a&stream=s&period=2024-01-01&name=none.mp4",
		base + "?secret={{secret}}&vhost=v&app=a&stream=s&name=none.mp4",
		base + "?secret={{secret}}&vhost=v&app=a&stream=s&customized_path=tmp_rel",
		base + "?secret={{secret}}&vhost=v&app=a&stream=%E4%B8%AD%E6%96%87",
	} {
		c.HTTP(recordGet(target), rules...)
	}
}

// TestRecordAPI_deleteCustom customized_path 是绝对路径时，录制目录就是它加上 record/<app>/<stream>/，
// 路径完全确定，不做任何规范化；目标不存在回 code -1。
func TestRecordAPI_deleteCustom(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestRecordAPI_deleteCustom"})
	rules := snapParamsRules()
	const base = "/index/api/deleteRecordDirectory?secret={{secret}}&vhost=v&app=a&stream=s"
	for _, extra := range []string{"&customized_path=/tmp/zlm_none", "&customized_path=/tmp/zlm_none/", "&customized_path=/tmp/zlm_none&period=2024-01-01&name=x.mp4"} {
		c.HTTP(recordGet(base+extra), rules...)
	}
}

// recordPathRule 规范化响应体里 path 字段 record/ 之前的根目录前缀：官方版在容器里、Go 版在各自的工作目录里，
// 根目录不同；record/ 以后的相对部分逐字比对。
func recordPathRule() harness.Rule {
	return harness.Rule{
		In: harness.InBody, Regex: `"path" : "([^"]*?)record/`, Shape: `.+`, Tag: "recordroot", Optional: true,
		Reason: "path 以各自的录制根目录（mp4_save_path 的绝对路径）开头，两个服务的根目录不同，只比对 record/ 以后的相对部分",
	}
}
