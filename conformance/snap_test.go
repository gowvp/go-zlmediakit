package conformance

import (
	"bytes"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/mediahost"
)

const (
	// snapRegenTimeout 是等「过期后重新截图」发生的最长时间。
	snapRegenTimeout = 30 * time.Second
	// snapRegenInterval 是轮询重新截图的间隔；每次轮询都是一次真实的 getSnap，命中缓存时几乎不花时间。
	snapRegenInterval = 200 * time.Millisecond
)

// snapParamsRules 是 getSnap、deleteSnapDirectory 参数用例的规则：缺 secret 或 secret 错误时响应头和响应体里有随机 cookie，
// 其余响应没有，所以全部允许不命中。
func snapParamsRules() []harness.Rule {
	return optionalRules(append(apiCommonRules(), wrongSecretRules()...))
}

// snapFormRequest 构造一条带表单体的 POST 请求。
func snapFormRequest(target, contentType, body string) harness.Request {
	return harness.Request{
		Method: "POST", Target: target, Body: []byte(body),
		Headers: []harness.Header{{Name: "Host", Value: "{{host}}"}, {Name: "Content-Type", Value: contentType}},
	}
}

// TestAPI_getSnap_params getSnap 的鉴权和必填参数：先查 secret，再查 url、timeout_sec、expire_sec 三个必填参数，
// 缺哪个都是同一条错误提示；参数可以放在查询串，也可以放在表单或 JSON 请求体里。这些请求都在启动 ffmpeg 之前就返回了。
func TestAPI_getSnap_params(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestAPI_getSnap_params"})
	rules := snapParamsRules()
	const base = "/index/api/getSnap"
	targets := []string{
		base,
		base + "?secret=wrong&url=http%3A%2F%2Fx%2Fy.mp4&timeout_sec=3&expire_sec=3",
		base + "?secret={{secret}}",
		base + "?secret={{secret}}&timeout_sec=3&expire_sec=3",
		base + "?secret={{secret}}&url=http%3A%2F%2Fx%2Fy.mp4&expire_sec=3",
		base + "?secret={{secret}}&url=http%3A%2F%2Fx%2Fy.mp4&timeout_sec=3",
		base + "?secret={{secret}}&url=&timeout_sec=3&expire_sec=3",
		base + "?secret={{secret}}&url=http%3A%2F%2Fx%2Fy.mp4&timeout_sec=&expire_sec=3",
	}
	for _, target := range targets {
		c.HTTP(harness.Request{Method: "GET", Target: target, Headers: []harness.Header{{Name: "Host", Value: "{{host}}"}}}, rules...)
	}
	form := "application/x-www-form-urlencoded"
	c.HTTP(snapFormRequest(base, form, "secret={{secret}}&timeout_sec=3&expire_sec=3"), rules...)
	c.HTTP(snapFormRequest(base, form, "timeout_sec=3&expire_sec=3&url=x"), rules...)
	c.HTTP(snapFormRequest(base, "application/json", `{"secret":"{{secret}}","timeout_sec":3,"expire_sec":3}`), rules...)
}

// TestAPI_getSnap_httpSource 用 HTTP 来源把 getSnap 的主路径走一遍：首次截图、同参数命中缓存（不再启动 ffmpeg）、
// Range 取部分字节、不满足的 Range、async=1 照样启动 ffmpeg、不同地址各占一个目录。
// JPEG 的字节随 ffmpeg 版本变化，所以只比对格式、尺寸、响应头和缓存行为。
func TestAPI_getSnap_httpSource(t *testing.T) {
	r := newSnapRig(t, "TestAPI_getSnap_httpSource")
	r.label("ok", "{base}/ok.mp4")
	r.label("async", "{base}/ok.mp4?async=1")
	r.label("query", "{base}/ok.mp4?a=1&b=2")

	first := r.observe("首次截图", snapCall{url: "{base}/ok.mp4"})
	r.observe("同参数再取命中缓存", snapCall{url: "{base}/ok.mp4", prev: &first})
	r.observe("换一个 expire_sec 也命中缓存", snapCall{url: "{base}/ok.mp4", expire: "100000", prev: &first})
	snapObserveRange(r, first)
	r.observe("async=1 照样启动 ffmpeg", snapCall{url: "{base}/ok.mp4?async=1", extra: []string{"async", "1"}})
	r.observe("带查询串的地址是另一个目录", snapCall{url: "{base}/ok.mp4?a=1&b=2"})
	r.observeTree("截图目录", snapRemoteRoot)
	r.observeLogs("ffmpeg 日志", snapRemoteLogDir)
}

// snapObserveRange 对已经缓存的截图发 Range 请求并记成观测：满足的区间回 206 加 Content-Range，
// 不满足的区间回 416；正文只有请求的那一段，并且是完整截图的前缀。
func snapObserveRange(r *snapRig, full snapResult) {
	r.t.Helper()
	size := len(full.body)
	for _, tc := range []struct{ name, spec string }{
		{"Range 取前 10 字节", "bytes=0-9"},
		{"Range 取最后 5 字节", "bytes=-5"},
		{"Range 起点越界", "bytes=" + strconv.Itoa(size+1000) + "-"},
	} {
		r.c.Doc(tc.name, func(srv harness.Server) (any, error) {
			f, err := snapGet(srv, snapTarget(srv, "getSnap",
				"url", r.expand(srv, "{base}/ok.mp4"), "timeout_sec", snapDefaultTimeout, "expire_sec", snapDefaultExpire),
				http.Header{"Range": {tc.spec}})
			if err != nil {
				return nil, err
			}
			kind, w, h := snapKind(f.body)
			_, _ = w, h // 只关心 kind，宽高在别的观测里比
			return map[string]any{
				"status":     f.status,
				"headers":    snapHeaderDoc(f, kind, size),
				"body_len":   len(f.body),
				"is_a_slice": len(f.body) > 0 && bytes.Contains(full.body, f.body),
			}, nil
		})
	}
}

// TestAPI_getSnap_expire 缓存的有效期：expire_sec 为负数时每次都算过期、都重新截图；为 0 时等到下一秒才算过期；
// 重新截图时旧文件先改成新时间戳的文件名，再写新内容，目录里始终只有一张图。过期是按文件名里的秒级时间戳算的，
// 用例靠重复请求加轮询等到过期发生，不假设服务器的时钟和测试机一致。
func TestAPI_getSnap_expire(t *testing.T) {
	r := newSnapRig(t, "TestAPI_getSnap_expire")
	r.label("ok", "{base}/ok.mp4")
	first := r.observe("首次截图", snapCall{url: "{base}/ok.mp4", expire: "300"})
	before := r.observeTree("首次之后的目录", snapRemoteRoot)
	r.observe("expire_sec 为负数每次都重新截图", snapCall{url: "{base}/ok.mp4", expire: "-1", prev: &first})
	r.observe("expire_sec 为负数再来一次", snapCall{url: "{base}/ok.mp4", expire: "-1", prev: &first})
	after := r.observeTree("重新截图之后的目录", snapRemoteRoot)
	if len(after.stamps["ok"]) == 1 && len(before.stamps["ok"]) == 1 && after.stamps["ok"][0] < before.stamps["ok"][0] {
		t.Fatalf("重新截图之后时间戳倒退: %v -> %v", before.stamps, after.stamps)
	}
	snapObserveRegen(r, "expire_sec 为 0 等到下一秒重新截图", "0")
	snapObserveRegen(r, "expire_sec 不是数字按 0 处理", "abc")
	snapObserveRegen(r, "expire_sec 写成 1e2 只取前面的整数 1", "1e2")
	r.observeTree("最终目录", snapRemoteRoot)
}

// snapObserveRegen 反复请求同一个地址，直到媒体源收到新请求（说明缓存过期、重新截图了）或超时；
// 文档里记录是否发生了重新截图，以及最后一次响应的格式。
func snapObserveRegen(r *snapRig, name, expire string) {
	r.t.Helper()
	r.c.Doc(name, func(srv harness.Server) (any, error) {
		deadline := time.Now().Add(snapRegenTimeout)
		for {
			res, err := r.call(srv, snapCall{url: "{base}/ok.mp4", expire: expire})
			if err != nil {
				return nil, err
			}
			if res.requested || time.Now().After(deadline) {
				doc := snapDoc(res.snapFetched, r.logo)
				doc["regenerated"] = res.requested
				return doc, nil
			}
			time.Sleep(snapRegenInterval) // 轮询间隔，不是等结果：是否重新截图由媒体源收到请求来判断，上面有总超时
		}
	})
}

// TestAPI_getSnap_staleOnFailure 缓存过期后重新截图失败（来源已经失效）时，仍然返回上一张截图，
// 目录里的文件改成新时间戳的名字；之后在有效期内再请求，继续用这张图，不再去连来源。
func TestAPI_getSnap_staleOnFailure(t *testing.T) {
	r := newSnapRig(t, "TestAPI_getSnap_staleOnFailure")
	r.label("flaky", "{base}"+mediahost.PathFlaky)
	first := r.observe("来源正常时截图", snapCall{url: "{base}" + mediahost.PathFlaky})
	r.host.Break()
	r.observe("来源失效后强制重新截图仍回旧图", snapCall{url: "{base}" + mediahost.PathFlaky, expire: "-1", prev: &first})
	r.observeTree("目录里只有一张图", snapRemoteRoot)
	r.observe("有效期内继续用这张图", snapCall{url: "{base}" + mediahost.PathFlaky, prev: &first})
}
