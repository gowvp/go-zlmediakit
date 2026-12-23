package conformance

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// changedEvents 是一次 WHIP 只推视频的完整通知数：rtsp、fmp4、ts、rtmp、hls 各一条注册和一条注销。
	changedEvents = 10
	// changedRegistered 是推流中就会收到的注册通知数；hls 的注册排在它们之后、最后一条注销之前。
	changedRegistered = 4
	// changedLastPacket 是推流的最后一个序号，和复现场景一致：只发 H.264 视频，约 60 个 RTP 包。
	changedLastPacket = 63
)

// changedTrack 把通知里的一条轨道压成可比较的文字：编码、类型、是否就绪、丢包字段的形状。
func changedTrack(raw any) string {
	tr, _ := raw.(map[string]any)
	loss := "absent"
	if v, ok := tr["loss"]; ok {
		loss = fmt.Sprint(lossKind(v))
	}
	return fmt.Sprintf("codec=%v type=%v ready=%v loss=%s", tr["codec_id"], tr["codec_type"], tr["ready"], loss)
}

// changedSummary 按到达顺序整理全部通知：前四条是否都是注册、hls 注册是否排在最后一条注销之前，
// 以及每个协议注册通知的轨道。hls 在复用器析构时才注册，位置在第 5 到第 7 条之间摆动（官方多次运行里
// 出现过 RRRRRUUUUU、RRRRURUUUU、RRRRUURUUU），所以不比具体位置，只比上面两条不变量；
// 前四条注册之间、注销之间的先后官方每次运行都可能不同，只比集合，原因见 TestStreamChangedWHIPRegist。
func changedSummary(t *testing.T, calls []harness.HookCall) map[string]any {
	t.Helper()
	var first4, late, unregist []string
	hlsAt, lastUnregist := -1, -1
	tracks := map[string]any{}
	for i, call := range calls {
		var obj map[string]any
		if err := json.Unmarshal(call.Body, &obj); err != nil {
			t.Fatal(err)
		}
		schema, _ := obj["schema"].(string)
		if obj["regist"] != true {
			unregist = append(unregist, schema)
			lastUnregist = i
			continue
		}
		if i < changedRegistered {
			first4 = append(first4, schema)
		} else {
			late = append(late, schema)
		}
		if schema == "hls" {
			hlsAt = i
		}
		list, _ := obj["tracks"].([]any)
		var items []string
		for _, raw := range list {
			items = append(items, changedTrack(raw))
		}
		tracks[schema] = items
	}
	slices.Sort(first4)
	slices.Sort(unregist)
	return map[string]any{
		"first_four_regist": len(first4) == changedRegistered, "hls_before_last_unregist": hlsAt >= 0 && hlsAt < lastUnregist,
		"registered_first": first4, "registered_late": late, "unregistered": unregist, "regist_tracks": tracks,
	}
}

// TestStreamChangedWHIPRegist 用 WHIP 只推 H.264 视频，核对 on_stream_changed 的注册通知：
// rtsp、hls 的 tracks 内容，以及 hls 注册排在其余注册之后、最后一条注销之前，都和官方版一致。
// 不比项：前四条注册之间的先后、注销之间的先后、hls 注册的具体位置。官方版多次运行就不同
// （rtmp 与 ts、rtsp 与 fmp4 出现过两种顺序，hls 在第 5 到第 7 条之间摆动），所以只比集合和上面的不变量。
func TestStreamChangedWHIPRegist(t *testing.T) {
	for _, tc := range []struct {
		name    string
		overlay []harness.ConfigOverlay
	}{
		{"default", []harness.ConfigOverlay{hlsOverlay("rtc", "externIP", "127.0.0.1")}},
		{"waitAddTrack0", lossRTCStart().ExtraOverlays},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := harness.StartHookServer(t)
			start := harness.StartOptions{Hook: h, HookNames: []string{"on_stream_changed"}, ExtraOverlays: tc.overlay}
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestStreamChangedWHIPRegist_" + tc.name, Mutates: "WHIP 只推视频并核对注册通知", Start: start})
			c.Doc("通知", func(srv harness.Server) (any, error) {
				pc, track := lossPublisher(t, srv, lossStream)
				lossSendVideo(t, track, false, lossFirstSeq, changedLastPacket)
				lossWaitOnline(t, srv, true)
				if err := pc.Close(); err != nil {
					return nil, err
				}
				calls, err := h.WaitFor(whipChanged, changedEvents, rtcDeadline)
				if err != nil {
					return nil, err
				}
				return changedSummary(t, calls), nil
			})
		})
	}
}

const (
	// slowChangedDelay 是接收端每次应答前故意等待的时间，模拟响应很慢的 Hook 接收端。
	slowChangedDelay = 2 * time.Second
	// slowChangedLimit 是推流结束（关闭连接）后，全部 10 条通知到达的时限。
	// 并发发送时，所有通知几乎同时到达；串行发送时，10 条通知要排队，需要「条数 × 应答延迟」，远超过这个时限。
	slowChangedLimit = 2 * slowChangedDelay
	// slowChangedHookBody 是接收端的成功应答体，和默认应答一致。
	slowChangedHookBody = `{"code":0,"msg":"success"}`
)

// TestStreamChangedSlowReceiver 接收端对 on_stream_changed 每次都等 slowChangedDelay 才应答时，
// 全部通知不会排队：官方版对每条通知各发一个请求，互不等待。用例只比较「全部到齐且没有排队」这个结果，
// 到达的具体先后官方版每次不同，见 TestStreamChangedWHIPRegist。
// 对应覆盖矩阵：并发（多条通知同时在途）、对端异常（接收端应答超慢）。
func TestStreamChangedSlowReceiver(t *testing.T) {
	h := harness.StartHookServer(t)
	h.SetHandler(whipChanged, harness.HookHandler{
		Headers: []harness.Header{{Name: "Content-Type", Value: "application/json"}, {Name: "Connection", Value: "close"}},
		Body:    []byte(slowChangedHookBody),
		Delay:   slowChangedDelay,
	})
	start := harness.StartOptions{Hook: h, HookNames: []string{"on_stream_changed"}, ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtc", "externIP", "127.0.0.1")}}
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestStreamChangedSlowReceiver", Mutates: "WHIP 只推视频，接收端应答很慢", Start: start})
	c.Doc("通知到齐", func(srv harness.Server) (any, error) {
		pc, track := lossPublisher(t, srv, lossStream)
		lossSendVideo(t, track, false, lossFirstSeq, changedLastPacket)
		lossWaitOnline(t, srv, true)
		closed := time.Now()
		if err := pc.Close(); err != nil {
			return nil, err
		}
		calls, err := h.WaitFor(whipChanged, changedEvents, slowChangedLimit+rtcDeadline)
		if err != nil {
			return nil, err
		}
		elapsed := time.Since(closed)
		if elapsed > slowChangedLimit {
			return nil, fmt.Errorf("推流结束后 %v 才收齐 %d 条通知，超过 %v：通知在排队发送", elapsed, len(calls), slowChangedLimit)
		}
		return map[string]any{"events": len(calls), "within_limit": true}, nil
	})
}
