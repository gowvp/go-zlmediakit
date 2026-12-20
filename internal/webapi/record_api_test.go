package webapi

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// postForm 为每次独立的表单校验创建连接池，避免复用服务端正在关闭的连接。
func postForm(t *testing.T, target string, form url.Values) map[string]any {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	resp, err := client.PostForm(target, form)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var res map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		t.Fatal(err)
	}
	return res
}

// TestAPI_RecordAPIs 测试录像接口的鉴权、必填参数和错误处理。
// 允许超长：需要集中测试 5 个录像接口在缺参、无流和删除目录时的响应。
func TestAPI_RecordAPIs(t *testing.T) {
	e := startAPI(t, "", nil)

	// 1. 缺密钥
	res := postForm(t, e.base+"/index/api/startRecord", url.Values{
		"secret": {"wrong"},
	})
	if int(res["code"].(float64)) != codeAuthFailed {
		t.Fatalf("错密钥期望 %d，实际 %v", codeAuthFailed, res["code"])
	}

	// 2. 缺参数
	res = postForm(t, e.base+"/index/api/startRecord", url.Values{
		"secret": {testSecret},
		"type":   {"1"},
	})
	if int(res["code"].(float64)) != codeInvalidArgs {
		t.Fatalf("缺参数期望 %d，实际 %v", codeInvalidArgs, res["code"])
	}

	// 3. 流不存在，回 -500
	res = postForm(t, e.base+"/index/api/startRecord", url.Values{
		"secret": {testSecret},
		"type":   {"1"},
		"vhost":  {media.DefaultVhost},
		"app":    {"live"},
		"stream": {"none"},
	})
	if int(res["code"].(float64)) != codeNotFound {
		t.Fatalf("流不存在期望 %d，实际 %v", codeNotFound, res["code"])
	}

	// 4. isRecording 流不存在，回 -500
	res = postForm(t, e.base+"/index/api/isRecording", url.Values{
		"secret": {testSecret},
		"type":   {"1"},
		"vhost":  {media.DefaultVhost},
		"app":    {"live"},
		"stream": {"none"},
	})
	if int(res["code"].(float64)) != codeNotFound {
		t.Fatalf("isRecording 流不存在期望 %d，实际 %v", codeNotFound, res["code"])
	}

	// 5. stopRecord 流不存在，回 -500
	res = postForm(t, e.base+"/index/api/stopRecord", url.Values{
		"secret": {testSecret},
		"type":   {"1"},
		"vhost":  {media.DefaultVhost},
		"app":    {"live"},
		"stream": {"none"},
	})
	if int(res["code"].(float64)) != codeNotFound {
		t.Fatalf("stopRecord 流不存在期望 %d，实际 %v", codeNotFound, res["code"])
	}

	// 6. deleteRecordDirectory 目录不存在回 -1
	res = postForm(t, e.base+"/index/api/deleteRecordDirectory", url.Values{
		"secret": {testSecret},
		"vhost":  {media.DefaultVhost},
		"app":    {"live"},
		"stream": {"none"},
	})
	if int(res["code"].(float64)) != codeOtherFailed {
		t.Fatalf("删除不存在目录期望 -1，实际 %v", res["code"])
	}
}
