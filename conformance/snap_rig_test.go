package conformance

import (
	"bytes"
	"cmp"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/mediahost"
)

const (
	// snapDefaultTimeout 和 snapDefaultExpire 是 getSnap 用例没有指定 timeout_sec、expire_sec 时用的值：
	// 超时给得宽（官方版启动 ffmpeg 慢），缓存有效期给得长（用例里不会自己过期）。
	snapDefaultTimeout = "30"
	snapDefaultExpire  = "300"
	// snapBasePlaceholder 是来源地址模板里表示媒体源地址前缀的占位符：官方版在容器里，Go 版在本机，地址前缀不同。
	snapBasePlaceholder = "{base}"
)

// snapRig 是一个 getSnap 用例的环境：用例本身、媒体源，以及用例里出现过的来源地址和实际生效的 ffmpeg 路径。
type snapRig struct {
	t     *testing.T
	c     *harness.Case
	host  *mediahost.Host
	logo  string
	bin   string
	names map[string]string
}

// snapCall 是一次 getSnap 请求的参数；timeout、expire 留空时用默认值。
// plusEncoded 为真时，查询串里的空格用加号表示（表单编码的写法），默认用 %20；
// hideRequested 为真时，观测文档里不记「来源有没有收到请求」（这一项取决于 ffmpeg 版本的行为时用）；
// prev 不为空时，文档里加「正文是否和上一次逐字节相同」。
type snapCall struct {
	url           string
	timeout       string
	expire        string
	extra         []string
	plusEncoded   bool
	hideRequested bool
	prev          *snapResult
}

// snapResult 是一次 getSnap 的结果：响应，以及这次请求有没有让媒体源收到新请求（收到就说明启动了 ffmpeg）。
type snapResult struct {
	snapFetched
	requested bool
}

// newSnapRig 生成素材、启动媒体源和被测服务（先套上让它用本机 ffmpeg 的覆盖，再套 overlays，后者优先）。
// 本机没有 ffmpeg 时跳过用例。
func newSnapRig(t *testing.T, name string, overlays ...harness.ConfigOverlay) *snapRig {
	t.Helper()
	harness.RequireFFmpeg(t)
	all := slices.Concat(harness.FFmpegOverlays(t), overlays)
	host := mediahost.Start(t, snapSampleMP4(t))
	c := harness.NewCase(t, harness.CaseOptions{
		Name:       name,
		NeedsLocal: true,
		Mutates:    "getSnap 在截图目录和日志目录里生成文件（服务随用例销毁）",
		Start:      harness.StartOptions{ExtraOverlays: all},
	})
	return &snapRig{t: t, c: c, host: host, logo: snapLogoSum(t), bin: snapBinFrom(all), names: map[string]string{}}
}

// snapBinFrom 返回覆盖列表里最后一个 ffmpeg.bin 的值；没有覆盖就是官方镜像里的默认路径。
func snapBinFrom(overlays []harness.ConfigOverlay) string {
	bin := snapOracleBin
	for _, o := range overlays {
		if o.Section == "ffmpeg" && o.Key == "bin" {
			bin = o.Value
		}
	}
	return bin
}

// expand 把来源地址模板里的 {base} 换成被测服务访问媒体源要用的地址前缀。
func (r *snapRig) expand(srv harness.Server, tmpl string) string {
	return strings.ReplaceAll(tmpl, snapBasePlaceholder, r.host.URL(srv.Target(), ""))
}

// label 登记一个来源地址模板的标签：目录和日志整理时，这个地址的 md5 目录名和地址本身都换成标签。
func (r *snapRig) label(label, tmpl string) { r.names[label] = tmpl }

// labels 按被测服务算出已登记地址的「md5 目录名 → 标签」对照表。
func (r *snapRig) labels(srv harness.Server) map[string]string {
	m := make(map[string]string, len(r.names))
	for label, tmpl := range r.names {
		m[snapMD5(r.expand(srv, tmpl))] = label
	}
	return m
}

// call 向 srv 发一次 getSnap：参数按 snapCall 里的取值，timeout、expire 留空时用默认值。
func (r *snapRig) call(srv harness.Server, sc snapCall) (snapResult, error) {
	before := r.host.TotalHits()
	kv := slices.Concat([]string{
		"url", r.expand(srv, sc.url),
		"timeout_sec", cmp.Or(sc.timeout, snapDefaultTimeout),
		"expire_sec", cmp.Or(sc.expire, snapDefaultExpire),
	}, sc.extra)
	target := snapTarget(srv, "getSnap", kv...)
	if sc.plusEncoded {
		target = strings.ReplaceAll(target, "%20", "+")
	}
	f, err := snapGet(srv, target, nil)
	return snapResult{snapFetched: f, requested: r.host.TotalHits() > before}, err
}

// observe 发一次 getSnap 并记成名为 name 的观测。文档里除了响应，默认还有「媒体源有没有收到新请求」；
// 返回这次的结果，供后面的步骤比较。
func (r *snapRig) observe(name string, sc snapCall) snapResult {
	r.t.Helper()
	var res snapResult
	r.c.Doc(name, func(srv harness.Server) (any, error) {
		got, err := r.call(srv, sc)
		if err != nil {
			return nil, err
		}
		res = got
		doc := snapDoc(got.snapFetched, r.logo)
		if !sc.hideRequested {
			doc["source_requested"] = got.requested
		}
		if sc.prev != nil {
			doc["same_bytes_as_previous"] = bytes.Equal(got.body, sc.prev.body)
		}
		return doc, nil
	})
	return res
}

// observeTree 把 remote 目录的内容记成名为 name 的观测，返回第一个服务上的内容（里面有每个标签下截图的时间戳）。
func (r *snapRig) observeTree(name, remote string) snapTree {
	r.t.Helper()
	var tree snapTree
	r.c.Doc(name, func(srv harness.Server) (any, error) {
		got, err := snapReadTree(r.t, srv, remote, r.labels(srv))
		if err != nil {
			return nil, err
		}
		tree = got
		return snapTreeDoc(got), nil
	})
	return tree
}

// normalizer 按被测服务组装日志整理用的替换表：来源地址和它的 md5 目录名换成标签，运行目录和 ffmpeg 路径换成占位。
func (r *snapRig) normalizer(srv harness.Server) snapNormalizer {
	type pair struct{ from, to string }
	var pairs []pair
	for label, tmpl := range r.names {
		u := r.expand(srv, tmpl)
		pairs = append(pairs, pair{u, "<url:" + label + ">"}, pair{snapMD5(u), "<md5:" + label + ">"})
	}
	work := srv.WorkDir()
	if resolved, err := filepath.EvalSymlinks(work); err == nil {
		pairs = append(pairs, pair{resolved, "<work>"})
	}
	pairs = append(pairs, pair{work, "<work>"}, pair{r.bin, "<bin>"})
	slices.SortStableFunc(pairs, func(a, b pair) int { return cmp.Compare(len(b.from), len(a.from)) })
	args := make([]string, 0, 2*len(pairs))
	for _, p := range pairs {
		args = append(args, p.from, p.to)
	}
	return newSnapNormalizer(args...)
}

// observeLogs 把 remote 目录里的 ffmpeg 日志记成名为 name 的观测。
func (r *snapRig) observeLogs(name, remote string) {
	r.t.Helper()
	r.c.Doc(name, func(srv harness.Server) (any, error) {
		return snapReadLogs(r.t, srv, remote, r.normalizer(srv))
	})
}
