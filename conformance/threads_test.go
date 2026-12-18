package conformance

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// threadCounts 是线程负载用例要覆盖的 -t 取值：最小的 1、偶数 2 与 6、以及不是 CPU 核数倍数的 3。
var threadCounts = []int{1, 2, 3, 6}

// TestThreads_threadsLoadByCount 比对 -t 取 1、2、3、6 时 getThreadsLoad 的条数、name、字段名与类型。
func TestThreads_threadsLoadByCount(t *testing.T) {
	for _, n := range threadCounts {
		t.Run(fmt.Sprintf("t%d", n), func(t *testing.T) {
			harness.PendingGo(t, "ZLM-57", "实现 getThreadsLoad 接口后删除本行")
			c := harness.NewCase(t, harness.CaseOptions{Start: harness.StartOptions{Threads: n}})
			rules := append(apiCommonRules(), threadsLoadRules()...)
			c.HTTP(apiReq("getThreadsLoad"), rules...)
		})
	}
}

// TestThreads_workThreadsLoadByCount 比对 -t 取 1、2、3、6 与默认 4 时 getWorkThreadsLoad 的条数、name、字段名与类型。
func TestThreads_workThreadsLoadByCount(t *testing.T) {
	for _, n := range append([]int{0}, threadCounts...) {
		t.Run(fmt.Sprintf("t%d", n), func(t *testing.T) {
			harness.PendingGo(t, "ZLM-57", "实现 getWorkThreadsLoad 接口后删除本行")
			c := harness.NewCase(t, harness.CaseOptions{Start: harness.StartOptions{Threads: n}})
			rules := append(apiCommonRules(), threadsLoadRules()...)
			c.HTTP(apiReq("getWorkThreadsLoad"), rules...)
		})
	}
}

// TestThreads_wrongSecret 比对 getThreadsLoad、getWorkThreadsLoad 在 secret 缺失（空值）、缺失（不带参数）和错误时的响应，确认两个接口都受鉴权保护。
func TestThreads_wrongSecret(t *testing.T) {
	queries := map[string]string{"empty": "?secret=", "missing": "", "wrong": "?secret=wrong"}
	for _, api := range []string{"getThreadsLoad", "getWorkThreadsLoad"} {
		for name, query := range queries {
			t.Run(api+"_"+name, func(t *testing.T) {
				harness.PendingGo(t, "ZLM-57", "实现 api.secret 鉴权后删除本行")
				c := harness.NewCase(t, harness.CaseOptions{})
				c.HTTP(harness.Request{Method: "GET", Target: "/index/api/" + api + query,
					Headers: []harness.Header{{Name: "Host", Value: "{{host}}"}}}, append(apiCommonRules(), wrongSecretRules()...)...)
			})
		}
	}
}

// threadsLoadItem 是 getThreadsLoad 数据数组里的一项。
type threadsLoadItem struct {
	Delay   int    `json:"delay"`
	FdCount int    `json:"fd_count"`
	Load    int    `json:"load"`
	Name    string `json:"name"`
}

// fdTotal 取一次 getThreadsLoad 的响应，返回全部条目 fd_count 之和。
func fdTotal(t *testing.T, c *harness.Case) int {
	t.Helper()
	resp := c.HTTP(apiReq("getThreadsLoad"), append(apiCommonRules(), threadsLoadRules()...)...)
	var body struct {
		Data []threadsLoadItem `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &body); err != nil {
		t.Fatalf("解析 getThreadsLoad 响应: %v\n%s", err, resp.Body)
	}
	total := 0
	for _, it := range body.Data {
		total += it.FdCount
	}
	return total
}

// TestThreads_fdCountGrowsWithConnections 比对「建立 8 条空闲长连接后，fd_count 总和增加」这一趋势：只比趋势不比数值，两个目标都要满足。
func TestThreads_fdCountGrowsWithConnections(t *testing.T) {
	harness.PendingGo(t, "ZLM-57", "实现 getThreadsLoad 接口后删除本行")
	c := harness.NewCase(t, harness.CaseOptions{})
	before := fdTotal(t, c)
	for range 8 {
		c.DialHTTP()
	}
	after := fdTotal(t, c)
	t.Logf("fd_count 总和：%d -> %d", before, after)
	if after < before+8 {
		t.Fatalf("8 条连接建立后 fd_count 总和应至少增加 8：%d -> %d", before, after)
	}
}
