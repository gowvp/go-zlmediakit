package conformance

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// snapNameTooLong 是「文件名太长」用例里单段名的长度：Linux 和 macOS 的单段名上限都是 255 字节，300 一定超出。
const snapNameTooLong = 300

// TestAPI_deleteSnapDirectory_params deleteSnapDirectory 的鉴权和必填参数：先查 secret，再查 vhost、app、stream；
// file 是选填；目标不存在也回成功。
func TestAPI_deleteSnapDirectory_params(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{Name: "TestAPI_deleteSnapDirectory_params"})
	rules := snapParamsRules()
	const base = "/index/api/deleteSnapDirectory"
	targets := []string{
		base,
		base + "?secret=wrong&vhost=v&app=a&stream=s",
		base + "?secret={{secret}}",
		base + "?secret={{secret}}&app=a&stream=s",
		base + "?secret={{secret}}&vhost=v&stream=s",
		base + "?secret={{secret}}&vhost=v&app=a",
		base + "?secret={{secret}}&vhost=v&app=a&stream=s",
		base + "?secret={{secret}}&vhost=v&app=a&stream=s&file=none.jpeg",
		base + "?secret={{secret}}&vhost=&app=a&stream=s",
	}
	for _, target := range targets {
		c.HTTP(harness.Request{Method: "GET", Target: target, Headers: []harness.Header{{Name: "Host", Value: "{{host}}"}}}, rules...)
	}
	c.HTTP(snapFormRequest(base, "application/x-www-form-urlencoded", "secret={{secret}}&vhost=v&app=a&stream=s"), rules...)
}

// snapObserveDelete 调用 deleteSnapDirectory 并记成观测：build 按被测服务给出参数（目录名里有 url 的 md5，两个服务不同）。
func snapObserveDelete(r *snapRig, name string, build func(srv harness.Server) []string) {
	r.t.Helper()
	r.c.Doc(name, func(srv harness.Server) (any, error) {
		f, err := snapGet(srv, snapTarget(srv, "deleteSnapDirectory", build(srv)...), nil)
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": f.status, "headers": snapHeaderDoc(f, "json", 0), "body": string(f.body)}, nil
	})
}

// snapDirArgs 返回删除「标签 label 对应的截图目录」要用的参数：目录是 snapRoot/<md5>，用 . 补齐 app 和 stream。
func snapDirArgs(r *snapRig, srv harness.Server, label string, extra ...string) []string {
	md5 := snapMD5(r.expand(srv, r.names[label]))
	return append([]string{"vhost", md5, "app", ".", "stream", "."}, extra...)
}

// TestAPI_deleteSnapDirectory_effects deleteSnapDirectory 的实际效果：目标路径是 snapRoot/<vhost>/<app>/<stream>/<file>，
// 目标不存在也回成功；删目录是递归删除；删完之后空的上级目录会一路向上删掉，连截图根目录本身也会（直到遇到非空目录）；
// vhost 写成 .. 会越出截图根目录，官方版把越界路径解析成截图根目录本身，于是整个截图根目录被删光（这是官方版的行为，照旧）；
// 重复删除、删不存在的东西都回成功；删完之后再截图会重新建出目录。
func TestAPI_deleteSnapDirectory_effects(t *testing.T) {
	r := newSnapRig(t, "TestAPI_deleteSnapDirectory_effects")
	r.label("a", "{base}/ok.mp4")
	r.label("b", "{base}/ok.mp4?b=1")
	r.observe("截图 a", snapCall{url: "{base}/ok.mp4"})
	r.observe("截图 b", snapCall{url: "{base}/ok.mp4?b=1"})
	r.observeTree("两个目录", snapRemoteRoot)

	snapObserveDelete(r, "删除不存在的路径", func(harness.Server) []string { return []string{"vhost", "v", "app", "a", "stream", "s"} })
	r.observeTree("不存在的路径没有影响", snapRemoteRoot)
	snapObserveDelete(r, "删除目录 a", func(srv harness.Server) []string { return snapDirArgs(r, srv, "a") })
	snapObserveDelete(r, "重复删除目录 a", func(srv harness.Server) []string { return snapDirArgs(r, srv, "a") })
	tree := r.observeTree("只剩目录 b", snapRemoteRoot)

	stamp := firstStamp(tree, "b")
	snapObserveDelete(r, "删除 b 里唯一的文件", func(srv harness.Server) []string {
		return snapDirArgs(r, srv, "b", "file", fmt.Sprintf("%d.jpeg", stamp))
	})
	r.observeTree("空目录一路向上删到截图根目录", snapRemoteRoot)

	r.observe("删完之后再截图会重新建出目录", snapCall{url: "{base}/ok.mp4"})
	r.observeTree("重新建出的目录", snapRemoteRoot)
	snapObserveDelete(r, "vhost 写成 .. 越界", func(harness.Server) []string { return []string{"vhost", "..", "app", "a", "stream", "s"} })
	r.observeTree("越界之后整个截图根目录没了", snapRemoteRoot)

	r.observe("再截图一次", snapCall{url: "{base}/ok.mp4"})
	snapObserveDelete(r, "用斜杠开头的参数", func(srv harness.Server) []string {
		return []string{"vhost", "/", "app", "/", "stream", "/", "file", "/" + snapMD5(r.expand(srv, r.names["a"]))}
	})
	r.observeTree("斜杠开头的参数删到了什么", snapRemoteRoot)
}

// TestAPI_deleteSnapDirectory_cascadeDir 删掉整个目录（路径以 / 结尾，没有 file 参数）之后，变空的上级目录同样一路向上删掉，
// 连截图根目录本身也会；这和删单个文件时的向上清理是同一个规则，官方版先去掉路径末尾的 / 再找上一级目录。
func TestAPI_deleteSnapDirectory_cascadeDir(t *testing.T) {
	r := newSnapRig(t, "TestAPI_deleteSnapDirectory_cascadeDir")
	r.label("a", "{base}/ok.mp4")
	r.observe("截图 a", snapCall{url: "{base}/ok.mp4"})
	r.observeTree("只有一个目录", snapRemoteRoot)
	snapObserveDelete(r, "删除目录 a", func(srv harness.Server) []string { return snapDirArgs(r, srv, "a") })
	r.observeTree("目录删掉之后截图根目录也没了", snapRemoteRoot)
}

// TestAPI_deleteSnapDirectory_failureStillOK 系统删不掉路径时接口照样回成功（官方版不看删除的返回值），
// 已有的截图一张都不会少：单段名超过 255 字节（系统报「文件名太长」）、路径中间一段是普通文件（系统报「不是目录」）；
// 最后一段是普通文件而路径以斜杠结尾时不算失败：官方版先去掉末尾的斜杠再删，文件照样被删掉，空目录一路向上清理。
func TestAPI_deleteSnapDirectory_failureStillOK(t *testing.T) {
	r := newSnapRig(t, "TestAPI_deleteSnapDirectory_failureStillOK")
	r.label("a", "{base}/ok.mp4")
	r.observe("截图 a", snapCall{url: "{base}/ok.mp4"})
	tree := r.observeTree("一个目录", snapRemoteRoot)
	file := fmt.Sprintf("%d.jpeg", firstStamp(tree, "a"))
	dirOf := func(srv harness.Server) string { return snapMD5(r.expand(srv, r.names["a"])) }

	snapObserveDelete(r, "vhost 单段名超过 255 字节", func(harness.Server) []string {
		return []string{"vhost", strings.Repeat("a", snapNameTooLong), "app", "a", "stream", "s"}
	})
	r.observeTree("名字过长没有影响", snapRemoteRoot)
	snapObserveDelete(r, "路径中间一段是普通文件", func(srv harness.Server) []string {
		return []string{"vhost", dirOf(srv), "app", file, "stream", "s"}
	})
	r.observeTree("中间一段是普通文件没有影响", snapRemoteRoot)
	snapObserveDelete(r, "最后一段是普通文件而路径以斜杠结尾", func(srv harness.Server) []string {
		return []string{"vhost", dirOf(srv), "app", ".", "stream", file}
	})
	r.observeTree("以斜杠结尾的普通文件有没有被删", snapRemoteRoot)
}

// firstStamp 返回 tree 里某个标签目录下第一张截图的时间戳；没有则返回 0。
func firstStamp(tree snapTree, label string) int64 {
	if s := tree.stamps[label]; len(s) > 0 {
		return s[0]
	}
	return 0
}
