package conformance

import (
	"slices"
	"sync"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// charsetSet 只修改字符集，便于把当次响应与下一次响应分开检查。
const charsetSet = "/index/api/setServerConfig?secret={{secret}}&http.charSet="

// TestConfigCharset 在同一条长连接上更新和读回，另开新连接检查两者没有各自缓存字符集。
func TestConfigCharset(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{
		Name: t.Name(), NeedsLocal: true, Mutates: "双向修改字符集并验证拒绝未授权修改",
	})
	ipGet(c, "/index/api/setServerConfig?http.charSet=gb2312")
	ipGet(c, "/index/api/setServerConfig?secret=invalid-secret&http.charSet=gb2312")
	conn := c.DialHTTP()
	read := ipRequest("GET", ipVersionSecret, nil)
	c.HTTPOn(conn, read, ipRules()...)
	// 固定四次更新，包含重复设置、空值和反向恢复。
	old := "utf-8"
	for _, charset := range []string{"gb2312", "gb2312", "", "utf-8"} {
		reader := c.DialHTTP()
		req := harness.Request{
			Target:  "/index/api/version?secret=" + c.Server().Secret(),
			Headers: []harness.Header{hdr("Host", harness.ServerAddr(c.Server(), c.Server().Ports().HTTP))},
		}
		var wg sync.WaitGroup
		wg.Go(func() { checkConcurrentCharset(t, reader, req, old, charset) })
		c.HTTPOn(conn, ipRequest("GET", charsetSet+charset, nil), ipRules()...)
		wg.Wait()
		old = charset
		c.HTTPOn(conn, read, ipRules()...)
		ipGet(c, ipVersionSecret)
	}
}

// checkConcurrentCharset 在独立连接上与写入并发读，调度顺序不固定，只接受切换前后的完整值。
// 并发请求不写进金样，避免把调度顺序当作协议要求。
func checkConcurrentCharset(t *testing.T, conn *harness.HTTPConn, req harness.Request, old, next string) {
	t.Helper()
	resp, err := conn.RoundTrip(req)
	if err != nil {
		t.Error(err)
		return
	}
	if code, ok := resp.JSONString("code"); !ok || code != "0" || resp.Status != 200 {
		t.Errorf("并发读取失败，HTTP %d，code=%q", resp.Status, code)
	}
	const prefix = "application/json; charset="
	if !slices.Contains(resp.Headers, hdr("Content-Type", prefix+old)) && !slices.Contains(resp.Headers, hdr("Content-Type", prefix+next)) {
		t.Errorf("并发响应的字符集既不是 %q 也不是 %q", old, next)
	}
}

// TestConfigCharsetSaveFailure 让两个服务都写不回配置，检查当次响应、内存生效和重复修改的计数。
func TestConfigCharsetSaveFailure(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{
		Name: t.Name(), NeedsLocal: true, Mutates: "阻止测试实例保存配置后修改字符集",
	})
	if err := harness.BlockConfigSave(t.Context(), c.Server()); err != nil {
		t.Fatal(err)
	}
	ipGet(c, charsetSet+"gb2312")
	ipGet(c, ipVersionSecret)
	ipGet(c, charsetSet+"gb2312")
}
