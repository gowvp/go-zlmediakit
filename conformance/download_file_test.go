package conformance

import (
	"net/url"
	"path/filepath"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestAPI_downloadFile_ok 比对 downloadFile 成功下载时的完整响应头与正文：文件取 MediaServer 工作目录下自带的 readme/index.html。
func TestAPI_downloadFile_ok(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestAPI_downloadFile_ok"})
	work := c.Server().WorkDir()
	if work == "" {
		t.Fatal("服务未提供工作目录，无法拼下载用的绝对路径")
	}
	file := filepath.Join(work, "www", "readme", "index.html")
	c.SetVar("dlfile", url.QueryEscape(file))
	q := "/index/api/downloadFile?secret={{secret}}&file_path={{dlfile}}&save_name=readme.txt"
	c.HTTP(harness.Request{
		Method: "GET",
		Target: q,
		Headers: []harness.Header{
			{Name: "Host", Value: "{{host}}"},
		},
	})
}
