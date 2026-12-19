package conformance

import (
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

const (
	// rtmpQuiet 给协议端留出收齐一批包的窗口，采样前还会检查连接和 API 的实际返回。
	rtmpQuiet = 300 * time.Millisecond
	// rtmpWatch 跨过两次会话管理周期，远小于对照组的 15 秒。
	rtmpWatch = 4600 * time.Millisecond
	// rtmpReportPath 是本组唯一开启的通知，避免别的 Hook 干扰计数。
	rtmpReportPath = "/index/hook/on_flow_report"
	// rtmpReportWait 是本地即时通知的观察上限。
	rtmpReportWait = 3 * time.Second
	// rtmpRetryFloor 防止不按配置直接重试也被算作通过，预留一秒调度余量。
	rtmpRetryFloor = 10 * time.Second
	// rtmpRetryWait 包括 11 秒重试间隔和本地收发余量。
	rtmpRetryWait = 15 * time.Second
)

// rtmpPublisher 在真实连接上等到发布许可，保证后续写包或修改配置时连接已经生效。
func rtmpPublisher(t *testing.T, srv harness.Server, stream string) *w.Session {
	t.Helper()
	s, err := w.Dial(harness.ServerAddr(srv, srv.Ports().RTMP))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.Setup()
	s.SendCmd(0, w.CreateStreamCmd(2))
	s.Drain("create")
	s.SendCmd(w.MediaStream, w.PublishCmd(3, stream, "live"))
	s.Drain("publish", w.Quiet(rtmpReportWait), w.StopAfter(w.IsAnyStatus))
	if !s.Saw("NetStream.Publish.Start") || s.Err() != nil || s.Closed() {
		t.Fatalf("发布未成功，关闭=%v 错误=%v", s.Closed(), s.Err())
	}
	return s
}

// rtmpBatch 一次发送固定的一批载荷，重复配置与元数据都通过原协议进入媒体源。
func rtmpBatch(t *testing.T, s *w.Session, batch string) {
	t.Helper()
	send := func(typ byte, csid uint32, p []byte) {
		s.Send(w.Msg{Type: typ, Stream: w.MediaStream, Payload: p}, csid)
	}
	switch batch {
	case "meta":
		send(w.TypeData, 4, w.SetDataFrame(w.Metadata()))
	case "config":
		send(w.TypeVideo, 7, w.H264Config())
		send(w.TypeAudio, 6, w.AACConfig())
	case "key":
		send(w.TypeVideo, 7, w.H264Key())
	case "audio":
		s.Send(w.Msg{Type: w.TypeAudio, Stream: w.MediaStream, Timestamp: 40, Payload: w.AACFrame()}, 6)
	default:
		t.Fatalf("未知媒体批次 %q", batch)
	}
	s.Drain(batch, w.Quiet(rtmpQuiet))
	if s.Err() != nil || s.Closed() {
		t.Fatalf("发送 %s 失败，关闭=%v 错误=%v", batch, s.Closed(), s.Err())
	}
}

// TestRTMP_sourceBytes 对照每批载荷之后的两个媒体 API，区分首次登记前的缓存、配置重发和实际广播的元数据。
func TestRTMP_sourceBytes(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "发布 live/count 并重复发送元数据"})
	c.Doc("同一路流各批次的媒体字节", func(srv harness.Server) (any, error) {
		s := rtmpPublisher(t, srv, "count")
		q := []string{"schema", "rtmp", "vhost", "__defaultVhost__", "app", "live", "stream", "count"}
		var out []any
		for _, batch := range []string{"meta", "config", "key", "audio", "config", "meta", "config", "meta", "config", "meta", "audio"} {
			rtmpBatch(t, s, batch)
			info := shellAPI(t, srv, "getMediaInfo", q...)
			list := shellAPI(t, srv, "getMediaList", q...)
			rows, _ := list["data"].([]any)
			var sizes []any
			for _, row := range rows {
				sizes = append(sizes, row.(map[string]any)["totalBytes"])
			}
			out = append(out, []any{batch, info["code"], info["totalBytes"], list["code"], sizes})
		}
		return out, nil
	})
}

// rtmpApply 确认真实 API 接受热更新，重复写相同值时也必须成功。
func rtmpApply(t *testing.T, srv harness.Server, kv ...string) {
	t.Helper()
	if res := shellAPI(t, srv, "setServerConfig", kv...); res["code"] != float64(0) {
		t.Fatalf("修改配置失败 %v", res)
	}
}

// rtmpEnd 用 deleteStream 主动退出，确认收尾不等待慢通知。
func rtmpEnd(t *testing.T, s *w.Session) {
	t.Helper()
	s.SendCmd(w.MediaStream, w.DeleteStreamCmd(5, 1))
	s.Drain("delete", w.UntilClosed(), w.MaxWait(rtmpReportWait))
	if !s.Closed() || s.Err() != nil {
		t.Fatalf("发布未及时退出，关闭=%v 错误=%v", s.Closed(), s.Err())
	}
}

// TestRTMP_hotFlow 在发布许可与退出之间切换阈值，两次切换方向相反，按流名区分是否上报。
func TestRTMP_hotFlow(t *testing.T) {
	h := harness.StartHookServer(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "修改流量阈值并发布两路流", Start: harness.StartOptions{Hook: h, HookNames: []string{"on_flow_report"}}})
	c.Doc("退出时的流量阈值", func(srv harness.Server) (any, error) {
		const key = "general.flowThreshold"
		rtmpApply(t, srv, key, "1")
		high := rtmpPublisher(t, srv, "raised")
		rtmpApply(t, srv, key, "64")
		rtmpEnd(t, high)
		low := rtmpPublisher(t, srv, "lowered")
		rtmpApply(t, srv, key, "1")
		rtmpEnd(t, low)
		calls, err := h.WaitFor(rtmpReportPath, 1, rtmpReportWait)
		if err != nil {
			return nil, err
		}
		var report struct {
			Stream string
			Player bool
		}
		if err := json.Unmarshal(calls[0].Body, &report); err != nil {
			return nil, err
		}
		if _, err := h.WaitFor(rtmpReportPath, 2, rtmpQuiet); err == nil {
			t.Fatal("阈值调高后仍有额外上报")
		}
		return report, nil
	})
}

// rtmpWaitAccepted 先从会话表确认服务端已接收未握手的 TCP 连接，再热改配置。
func rtmpWaitAccepted(t *testing.T, srv harness.Server) {
	t.Helper()
	shellWaitFor(t, "推流和未握手连接均已登记", func() bool {
		rows, _ := shellAPI(t, srv, "getAllSession")["data"].([]any)
		count := 0
		for _, row := range rows {
			if row.(map[string]any)["typeid"] == "mediakit::RtmpSession" {
				count++
			}
		}
		return count >= 2
	})
}

// TestRTMP_hotTimeout 在同一对未握手和已发布连接上热改时限，两次检查都以服务端实际断开为准。
func TestRTMP_hotTimeout(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "改变握手和推流保活超时"})
	c.Doc("存量连接跟踪超时配置", func(srv harness.Server) (any, error) {
		var out []bool
		apply := func(v string) { rtmpApply(t, srv, "rtmp.handshakeSecond", v, "rtmp.keepAliveSecond", v) }
		for _, pair := range [][2]string{{"15", "1"}, {"1", "15"}} {
			apply(pair[0])
			s := rtmpPublisher(t, srv, "idle"+pair[0])
			bare, err := net.DialTimeout("tcp", harness.ServerAddr(srv, srv.Ports().RTMP), rtmpReportWait)
			if err != nil {
				return nil, err
			}
			defer func() {
				_ = bare.Close() // 尽力清理：测试端退出未握手连接
			}()
			rtmpWaitAccepted(t, srv)
			apply(pair[1])
			s.Drain("idle", w.UntilClosed(), w.MaxWait(rtmpWatch))
			if s.Err() != nil {
				return nil, s.Err()
			}
			if err := bare.SetReadDeadline(time.Now().Add(rtmpWatch)); err != nil {
				return nil, err
			}
			var b [1]byte
			_, err = bare.Read(b[:])
			if err == nil {
				t.Fatal("未握手的连接不应收到响应数据")
			}
			netErr, ok := err.(net.Error)
			out = append(out, s.Closed(), !ok || !netErr.Timeout())
		}
		return out, nil
	})
}

// TestRTMP_flowRetry 让首次 HTTP 500 与下一次请求间隔超过十秒，核对退出后仍按配置投递同一份报告。
func TestRTMP_flowRetry(t *testing.T) {
	h := harness.StartHookServer(t)
	h.SetHandler(rtmpReportPath, harness.HookHandler{StatusCode: 500, Body: []byte("retry")})
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "发布退出并观察流量通知重试", Start: harness.StartOptions{
		Hook: h, HookNames: []string{"on_flow_report"}, ExtraOverlays: []harness.ConfigOverlay{
			{Section: "general", Key: "flowThreshold", Value: "1"},
			{Section: "hook", Key: "timeoutSec", Value: "15"},
			{Section: "hook", Key: "retry", Value: "1"},
			{Section: "hook", Key: "retry_delay", Value: "11"},
		},
	}})
	c.Doc("长间隔重试", func(srv harness.Server) (any, error) {
		s := rtmpPublisher(t, srv, "retry")
		start := time.Now()
		rtmpEnd(t, s)
		calls, err := h.WaitFor(rtmpReportPath, 2, rtmpRetryWait)
		if err != nil {
			return nil, err
		}
		if time.Since(start) < rtmpRetryFloor {
			t.Fatal("未等待配置的重试间隔")
		}
		var out []string
		for _, call := range calls {
			var report struct{ Stream string }
			if err := json.Unmarshal(call.Body, &report); err != nil {
				return nil, err
			}
			out = append(out, report.Stream)
		}
		return out, nil
	})
}

// TestRTMP_metadataFallback 推流端不声明轨道时，区分首个关键帧登记和音视频首帧齐备后补发元数据的两个时点。
func TestRTMP_metadataFallback(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "发布不带元数据的 live/fallback"})
	c.Doc("缺省元数据重建时的源字节", func(srv harness.Server) (any, error) {
		s := rtmpPublisher(t, srv, "fallback")
		var out []any
		for _, batch := range []string{"config", "key", "audio", "config", "audio", "key"} {
			rtmpBatch(t, s, batch)
			info := shellAPI(t, srv, "getMediaInfo", "schema", "rtmp", "vhost", "__defaultVhost__", "app", "live", "stream", "fallback")
			out = append(out, []any{batch, info["code"], info["totalBytes"]})
		}
		return out, nil
	})
}
