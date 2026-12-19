package conformance

import (
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/mediahost"
)

const (
	// snapKillTimeoutSec 是「来源挂起」用例的 timeout_sec：到点后先发终止信号，ffmpeg 收到就会退出。
	snapKillTimeoutSec = 2
	// snapFractionTimeout 是小数超时用例的 timeout_sec（1.5 秒）。
	snapFractionTimeout = 1500 * time.Millisecond
	// snapKillSlack 是超时之后允许多出来的时间：终止信号后最多等 2 秒再强杀，加上启动、收尾的余量。
	snapKillSlack = 15 * time.Second
	// snapPeerEndTimeout 是等「ffmpeg 被杀、来源收到断开」的最长时间。
	snapPeerEndTimeout = 20 * time.Second
	// snapFastReply 是「不应该等 ffmpeg 的回复」的上限：占位文件已存在时应当立刻回默认图。
	snapFastReply = 10 * time.Second
	// snapBurst 是同时发起的相同请求个数。
	snapBurst = 6
	// snapScheduleTimeoutText 是排队超时（timeout_sec 小于等于排队用掉的时间）时官方版回的纯文本。
	snapScheduleTimeoutText = "wait work poller schedule snap task timeout"
)

// TestAPI_getSnap_failure 来源取不到（404、连接被拒、地址不合法）时，响应一律是默认截图（www/logo.png，逐字节相同），
// 不是错误 JSON；失败也会在目录里留下 0 字节的占位文件，有效期内的重复请求直接回默认图，不再启动 ffmpeg；
// expire_sec 为负数时每次都重新尝试。
func TestAPI_getSnap_failure(t *testing.T) {
	r := newSnapRig(t, "TestAPI_getSnap_failure")
	r.label("none", "{base}/none.mp4")
	r.label("refused", "http://127.0.0.1:1/x.mp4")
	r.label("scheme", "foo://bar/x")
	r.label("garbage", "not a url")

	r.observe("来源 404", snapCall{url: "{base}/none.mp4"})
	r.observe("占位文件挡住重复请求", snapCall{url: "{base}/none.mp4"})
	r.observeTree("失败留下的占位文件", snapRemoteRoot)
	r.observe("expire_sec 为负数再试一次", snapCall{url: "{base}/none.mp4", expire: "-1"})
	r.observe("连接被拒绝", snapCall{url: "http://127.0.0.1:1/x.mp4"})
	r.observe("不认识的协议", snapCall{url: "foo://bar/x"})
	r.observe("不是地址", snapCall{url: "not a url"})
	r.observeTree("最终目录", snapRemoteRoot)
}

// TestAPI_getSnap_waitTimeoutText timeout_sec 为负数时，只有在这个进程还没有成功截过图（或者没配默认截图）的情况下，
// 才会回纯文本 "wait work poller schedule snap task timeout"，其余失败都回默认截图；
// 同一个地址的第二次请求撞上占位文件，回的是默认截图。成功截过一次之后，负数超时也回默认截图。
func TestAPI_getSnap_waitTimeoutText(t *testing.T) {
	r := newSnapRig(t, "TestAPI_getSnap_waitTimeoutText")
	r.observe("还没成功过：负数超时回文本", snapCall{url: "{base}/neg1.mp4", timeout: "-1"})
	r.observe("同一个地址再请求回默认截图", snapCall{url: "{base}/neg1.mp4", timeout: "-1"})
	r.c.Doc("超时 0 秒", func(srv harness.Server) (any, error) { return snapZeroTimeoutDoc(r, srv) })
	r.observe("第一次成功截图", snapCall{url: "{base}/ok.mp4"})
	r.observe("成功过之后：负数超时回默认截图", snapCall{url: "{base}/neg2.mp4", timeout: "-1"})
}

// snapZeroTimeoutDoc 发一个 timeout_sec 为 0 的请求。回超时文本还是默认截图，取决于排队用了几毫秒：
// 一毫秒都没用就会启动 ffmpeg 再立刻终止它（结果是默认截图），用了就直接回文本。
// 两种结果都是官方版的正常表现，所以只记「回的是这两种之一」。
func snapZeroTimeoutDoc(r *snapRig, srv harness.Server) (any, error) {
	res, err := r.call(srv, snapCall{url: "{base}/zero.mp4", timeout: "0"})
	if err != nil {
		return nil, err
	}
	doc := snapDoc(res.snapFetched, r.logo)
	isText := doc["kind"] == "text" && doc["text"] == snapScheduleTimeoutText
	return map[string]any{"status": doc["status"], "text_or_default_snap": isText || doc["default_snap"] == true}, nil
}

// TestAPI_getSnap_killOnTimeout 来源一直不回（ffmpeg 卡住）时，到 timeout_sec 就终止 ffmpeg，响应是默认截图；
// 来源那头能看到连接被断开，说明 ffmpeg 真的被杀掉了；同一个地址在有效期内再请求不会再启动 ffmpeg。
func TestAPI_getSnap_killOnTimeout(t *testing.T) {
	r := newSnapRig(t, "TestAPI_getSnap_killOnTimeout")
	r.c.Doc("来源挂起，超时后回默认截图", func(srv harness.Server) (any, error) {
		res, err := r.call(srv, snapCall{url: "{base}" + mediahost.PathHang, timeout: strconv.Itoa(snapKillTimeoutSec)})
		if err != nil {
			return nil, err
		}
		doc := snapDoc(res.snapFetched, r.logo)
		doc["source_requested"] = res.requested
		doc["waited_for_timeout"] = res.elapsed >= snapKillTimeoutSec*time.Second
		doc["returned_soon_after"] = res.elapsed < snapKillTimeoutSec*time.Second+snapKillSlack
		doc["ffmpeg_disconnected"] = r.host.WaitEnded(mediahost.PathHang, 1, snapPeerEndTimeout)
		return doc, nil
	})
	r.observe("同一个地址在有效期内不再启动 ffmpeg", snapCall{url: "{base}" + mediahost.PathHang, timeout: strconv.Itoa(snapKillTimeoutSec)})
	r.c.Doc("timeout_sec 可以是小数", func(srv harness.Server) (any, error) {
		res, err := r.call(srv, snapCall{url: "{base}" + mediahost.PathHang + "?frac=1", timeout: "1.5"})
		if err != nil {
			return nil, err
		}
		doc := snapDoc(res.snapFetched, r.logo)
		doc["waited_at_least_1_5s"] = res.elapsed >= snapFractionTimeout
		doc["returned_soon_after"] = res.elapsed < snapFractionTimeout+snapKillSlack
		return doc, nil
	})
}

// TestAPI_getSnap_concurrent 并发行为：来源很慢时，第一个请求在等 ffmpeg，同一个地址的第二个请求撞上占位文件，
// 立刻回默认截图，不会合并也不会再启动 ffmpeg；第一个请求完成后，再请求命中缓存。
// 同一时刻发起的多个相同请求，每个响应都必须是 JPEG 或默认截图，至少有一个是 JPEG（官方版没有互斥，
// 具体几个是 JPEG 取决于线程调度，所以只比对这些不变量）。
func TestAPI_getSnap_concurrent(t *testing.T) {
	r := newSnapRig(t, "TestAPI_getSnap_concurrent")
	r.label("slow", "{base}"+mediahost.PathSlow)
	r.label("burst", "{base}/ok.mp4?burst=1")
	var first snapResult
	r.c.Doc("慢来源上的两个并发请求", func(srv harness.Server) (any, error) {
		res, doc, err := snapRunSlowPair(r, srv)
		first = res
		return doc, err
	})
	r.observe("第一个请求完成之后命中缓存", snapCall{url: "{base}" + mediahost.PathSlow, prev: &first})
	r.c.Doc("同时发起多个相同请求", func(srv harness.Server) (any, error) { return snapRunBurst(r, srv) })
	r.observeTree("目录", snapRemoteRoot)
}

// snapRunSlowPair 在慢来源上先发第一个请求，等 ffmpeg 到达来源之后再发第二个请求，放行来源后收第一个请求的结果；
// 返回第一个请求的结果和整理好的文档。
func snapRunSlowPair(r *snapRig, srv harness.Server) (snapResult, map[string]any, error) {
	type outcome struct {
		res snapResult
		err error
	}
	firstDone := make(chan outcome, 1)
	go func() {
		res, err := r.call(srv, snapCall{url: "{base}" + mediahost.PathSlow})
		firstDone <- outcome{res, err}
	}()
	if !r.host.WaitHits(mediahost.PathSlow, 1, snapPeerEndTimeout) {
		return snapResult{}, nil, errSnapNotArrived
	}
	second, err := r.call(srv, snapCall{url: "{base}" + mediahost.PathSlow})
	if err != nil {
		return snapResult{}, nil, err
	}
	r.host.Release()
	got := <-firstDone
	if got.err != nil {
		return snapResult{}, nil, got.err
	}
	secondDoc := snapDoc(second.snapFetched, r.logo)
	secondDoc["source_requested"] = second.requested
	secondDoc["replied_without_waiting"] = second.elapsed < snapFastReply
	return got.res, map[string]any{"first": snapDoc(got.res.snapFetched, r.logo), "second_while_first_running": secondDoc}, nil
}

// snapRunBurst 同时发起 snapBurst 个相同请求，返回不变量：每个响应都有效、至少有一个 JPEG。
func snapRunBurst(r *snapRig, srv harness.Server) (any, error) {
	results := make([]snapResult, snapBurst)
	errs := make([]error, snapBurst)
	var wg sync.WaitGroup
	for i := range snapBurst {
		wg.Go(func() { results[i], errs[i] = r.call(srv, snapCall{url: "{base}/ok.mp4?burst=1"}) })
	}
	wg.Wait()
	valid, jpegs := 0, 0
	for i, res := range results {
		if errs[i] != nil {
			return nil, errs[i]
		}
		doc := snapDoc(res.snapFetched, r.logo)
		kind, _ := doc["kind"].(string)
		isDefault, _ := doc["default_snap"].(bool)
		if res.status == http.StatusOK && (kind == "jpeg" || kind == "png" && isDefault) {
			valid++
		}
		if kind == "jpeg" {
			jpegs++
		}
	}
	return map[string]any{"all_replies_valid": valid == snapBurst, "at_least_one_jpeg": jpegs >= 1}, nil
}
