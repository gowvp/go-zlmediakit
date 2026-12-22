package conformance

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

const (
	// edgeBatchSize 与复现输入一致，让每批都能跨过发送缓存。
	edgeBatchSize = 20
	// edgeStepMS 是相邻音视频帧的时间差，避免倒退导致重置。
	edgeStepMS = 40
	// edgeNegative 是按无符号整数解释的负值。
	edgeNegative = "-1"
	// edgeWrapKB 乘 1024 后恰好绕回零。
	edgeWrapKB = "4194304"
)

// edgeDial 在同一台隔离服务上分别建立明文和 TLS 会话，避免两条路径使用不同配置。
func edgeDial(t *testing.T, srv harness.Server, secure bool, name string, play bool) *w.Session {
	t.Helper()
	var s *w.Session
	var err error
	if secure {
		s, err = w.DialTLS(harness.ServerAddr(srv, srv.Ports().Shell), &tls.Config{InsecureSkipVerify: true}) // 测试台使用自签证书。
	} else {
		s, err = w.Dial(harness.ServerAddr(srv, srv.Ports().RTMP))
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.Setup()
	s.SendCmd(0, w.CreateStreamCmd(2))
	s.Drain("create")
	status := "NetStream.Publish.Start"
	if play {
		s.SendCmd(w.MediaStream, w.PlayCmd(4, name))
		status = "NetStream.Play.Start"
	} else {
		s.SendCmd(w.MediaStream, w.PublishCmd(3, name, "live"))
	}
	s.Drain("start", w.Quiet(rtmpReportWait), w.StopAfter(w.IsAnyStatus))
	if !s.Saw(status) || s.Err() != nil || s.Closed() {
		t.Fatalf("%s 未收到 %s: %v", name, status, s.Err())
	}
	return s
}

// edgeSessions 只统计两种 RTMP 会话，排除检查本身的 HTTP 连接。
func edgeSessions(t *testing.T, srv harness.Server) []string {
	rows, _ := shellAPI(t, srv, "getAllSession")["data"].([]any)
	var out []string
	for _, r := range rows {
		row := r.(map[string]any)
		if strings.Contains(row["typeid"].(string), "RtmpSession") {
			out = append(out, row["id"].(string))
		}
	}
	slices.Sort(out)
	return out
}

// edgeTimeout 同时观察未握手和已发布的两类连接，核对热更新没有替换原会话。
func edgeTimeout(t *testing.T, srv harness.Server, hs, ka string) []bool {
	rtmpApply(t, srv, "rtmp.handshakeSecond", "15", "rtmp.keepAliveSecond", "15")
	a := edgeDial(t, srv, false, "plain"+hs+ka, false)
	b := edgeDial(t, srv, true, "tls"+hs+ka, false)
	defer a.Close()
	defer b.Close()
	bare, err := net.DialTimeout("tcp", harness.ServerAddr(srv, srv.Ports().RTMP), rtmpReportWait)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = bare.Close() // 尽力清理：关闭测试连接
	}()
	shellWaitFor(t, "三路登记", func() bool { return len(edgeSessions(t, srv)) == 3 })
	before := edgeSessions(t, srv)
	rtmpApply(t, srv, "rtmp.handshakeSecond", hs, "rtmp.keepAliveSecond", ka)
	cfg := shellAPI(t, srv, "getServerConfig")["data"].([]any)[0].(map[string]any)
	if cfg["rtmp.handshakeSecond"] != hs || cfg["rtmp.keepAliveSecond"] != ka {
		t.Fatal("时限回读不一致")
	}
	<-time.After(rtmpWatch)
	after := edgeSessions(t, srv)
	for _, id := range after {
		if !slices.Contains(before, id) {
			t.Fatal("连接被替换")
		}
	}
	a.Drain("plain", w.Quiet(rtmpQuiet))
	b.Drain("tls", w.Quiet(rtmpQuiet))
	if err := bare.SetReadDeadline(time.Now().Add(rtmpQuiet)); err != nil {
		t.Fatal(err)
	}
	var data [1]byte
	_, err = bare.Read(data[:])
	e, ok := err.(net.Error)
	return []bool{ok && e.Timeout(), !a.Closed(), !b.Closed(), len(after) == 3}
}

// TestRTMPEdgeTimeout 负数和零分别与正常短时限对照，交叉设置可识别误用另一项的情况。
func TestRTMPEdgeTimeout(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "切换 RTMP 超时", Start: harness.StartOptions{EnableRTMPS: true}})
	c.Doc("未握手、推流、TLS 推流、三路仍登记", func(srv harness.Server) (any, error) {
		out := map[string][]bool{}
		for _, p := range [][2]string{{edgeNegative, edgeNegative}, {"0", "0"}, {"1", "1"}, {edgeNegative, "1"}, {"1", edgeNegative}} {
			shellWaitFor(t, "旧连接释放", func() bool { return len(edgeSessions(t, srv)) == 0 })
			out[p[0]+"/"+p[1]] = edgeTimeout(t, srv, p[0], p[1])
		}
		return out, nil
	})
}

// edgeMore 每次写入连续的一批数据，用真实包和后续播放观察发送结果。
func edgeMore(s *w.Session, batch int) {
	for i := range edgeBatchSize {
		ts := uint32((2 + batch*edgeBatchSize + i) * edgeStepMS)
		s.Send(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Timestamp: ts, Payload: w.H264Inter()}, 7)
		s.Send(w.Msg{Type: w.TypeAudio, Stream: w.MediaStream, Timestamp: ts, Payload: w.AACFrame()}, 6)
	}
	s.Drain("more", w.Quiet(rtmpQuiet))
}

// edgePair 在播放器加入前先准备完整 GOP，避免缓存与当前批次混在一起。
func edgePair(t *testing.T, srv harness.Server, secure bool, name string) (*w.Session, *w.Session) {
	pub := edgeDial(t, srv, secure, name, false)
	for _, kind := range []string{"meta", "config", "key", "audio"} {
		rtmpBatch(t, pub, kind)
	}
	edgeMore(pub, 0)
	player := edgeDial(t, srv, secure, name, true)
	player.Drain("cache", w.Quiet(rtmpQuiet))
	return pub, player
}

// edgeQuery 限定本轮流，使流量与上一次关闭互不干扰。
func edgeQuery(name string) []string {
	return []string{"schema", "rtmp", "vhost", "__defaultVhost__", "app", "live", "stream", name}
}

// edgeClose 强关后等待两端离线，避免下一轮切换阈值时上一轮还没有结算。
func edgeClose(t *testing.T, srv harness.Server, name string) {
	res := shellAPI(t, srv, "close_streams", append(edgeQuery(name), "force", "1")...)
	if res["count_closed"] != float64(1) {
		t.Fatalf("强关失败 %v", res)
	}
	shellWaitFor(t, "推拉连接释放", func() bool { return len(edgeSessions(t, srv)) == 0 })
}

// edgeReports 按角色和流名排序，忽略并发回调的到达次序，保留重复项与精确字节数。
func edgeReports(t *testing.T, h *harness.HookServer) []string {
	var out []string
	for _, call := range h.Records() {
		var r struct {
			Stream     string
			Player     bool
			TotalBytes uint64
		}
		if err := json.Unmarshal(call.Body, &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s/%t/%d", r.Stream, r.Player, r.TotalBytes))
	}
	slices.Sort(out)
	return out
}

// TestRTMPEdgeFlow 先推拉再改阈值，验证会话实际关闭时采用的数值和溢出边界。
func TestRTMPEdgeFlow(t *testing.T) {
	h := harness.StartHookServer(t)
	opt := harness.StartOptions{EnableRTMPS: true, Hook: h, HookNames: []string{"on_flow_report"}, ExtraOverlays: []harness.ConfigOverlay{{Section: "general", Key: "flowThreshold", Value: edgeNegative}}}
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "切换流量阈值并强关推拉", Start: opt})
	c.Doc("强关流量报告", func(srv harness.Server) (any, error) {
		for _, secure := range []bool{false, true} {
			edgeThresholds(t, srv, secure)
		}
		if _, err := h.WaitFor(rtmpReportPath, 12, rtmpReportWait); err != nil {
			return nil, err
		}
		if _, err := h.WaitFor(rtmpReportPath, 13, rtmpQuiet); err == nil {
			t.Fatal("出现额外流量回调")
		}
		return edgeReports(t, h), nil
	})
}

// edgeReceive 读到静默才统计本批实际收到的包，防止漏记延后刷出的数据。
func edgeReceive(s *w.Session) [2]int {
	var counts [2]int
	s.Drain("round", w.Quiet(rtmpQuiet), w.StopAfter(func(m w.Message) bool {
		switch m.Type {
		case w.TypeVideo:
			counts[0]++
		case w.TypeAudio:
			counts[1]++
		}
		return false
	}))
	return counts
}

// edgeProxy 直通时看原始包是否暂停和恢复，重新封装时观察切回直通会不会断开已有推流。
func edgeProxy(t *testing.T, srv harness.Server, secure bool, sequence string) []any {
	const key = "rtmp.directProxy"
	name := fmt.Sprintf("edge%t%s", secure, sequence)
	rtmpApply(t, srv, key, sequence[:1])
	pub, player := edgePair(t, srv, secure, name)
	defer pub.Close()
	defer player.Close()
	var out []any
	for i, value := range sequence {
		rtmpApply(t, srv, key, string(value))
		edgeMore(pub, i+1)
		if pub.Closed() {
			out = append(out, "推流断开")
			break
		}
		if pub.Err() != nil {
			t.Fatal(pub.Err())
		}
		counts := edgeReceive(player)
		info := shellAPI(t, srv, "getMediaInfo", edgeQuery(name)...)
		out = append(out, []any{counts, info["totalBytes"], info["readerCount"], player.Closed()})
	}
	if !pub.Closed() {
		edgeClose(t, srv, name)
	}
	return out
}

// TestRTMPEdgeProxy 固定开关与热切换使用同样的推流输入，排除其他协议的转封装影响。
func TestRTMPEdgeProxy(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "切换直通并核对播放", Start: harness.StartOptions{EnableRTMPS: true}})
	c.Doc("各批音视频包、源字节和读者", func(srv harness.Server) (any, error) {
		rtmpApply(t, srv, "protocol.enable_hls", "0", "protocol.enable_rtsp", "0", "protocol.enable_fmp4", "0", "protocol.enable_ts", "0")
		out := map[string][]any{}
		for _, secure := range []bool{false, true} {
			for _, seq := range []string{"1001", "1111", "0000", "0110"} {
				shellWaitFor(t, "旧连接释放", func() bool { return len(edgeSessions(t, srv)) == 0 })
				out[fmt.Sprintf("%t/%s", secure, seq)] = edgeProxy(t, srv, secure, seq)
			}
		}
		return out, nil
	})
}

// edgeThresholds 从启动配置开始推拉，再在关闭前热改；最后一条重封装流用来核对末帧字节数。
func edgeThresholds(t *testing.T, srv harness.Server, secure bool) {
	const key = "general.flowThreshold"
	rtmpApply(t, srv, "rtmp.directProxy", "1")
	for i, value := range []string{edgeNegative, edgeWrapKB, "0", "1024"} {
		name := fmt.Sprintf("flow%t%d", secure, i)
		if i > 0 || secure {
			rtmpApply(t, srv, key, "1")
		}
		edgePair(t, srv, secure, name)
		if i > 0 || secure {
			rtmpApply(t, srv, key, value)
		}
		edgeClose(t, srv, name)
	}
	rtmpApply(t, srv, key, "1", "rtmp.directProxy", "0")
	name := fmt.Sprintf("remux%t", secure)
	pub, player := edgePair(t, srv, secure, name)
	for i := range 4 {
		edgeMore(pub, i+1)
		if counts := edgeReceive(player); counts != [2]int{edgeBatchSize, edgeBatchSize} {
			t.Fatalf("重封装批次 %d 收到 %v", i, counts)
		}
	}
	edgeClose(t, srv, name)
}

// edgeEarly 在首批配置到达前切换模式，逐包观察媒体源登记与推流连接，防止提前断流。
func edgeEarly(t *testing.T, srv harness.Server, secure bool, seq string) []any {
	const key = "rtmp.directProxy"
	name := fmt.Sprintf("early%t%s", secure, seq)
	rtmpApply(t, srv, key, seq[:1])
	s := edgeDial(t, srv, secure, name, false)
	defer s.Close()
	rtmpBatch(t, s, "meta")
	rtmpApply(t, srv, key, seq[1:2])
	var out []any
	for i, batch := range []string{"config", "key", "audio", "more", "more"} {
		switch batch {
		case "key":
			s.Send(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Payload: w.H264Key()}, 7)
			s.Drain(batch, w.Quiet(rtmpQuiet))
		case "audio":
			s.Send(w.Msg{Type: w.TypeAudio, Stream: w.MediaStream, Timestamp: edgeStepMS, Payload: w.AACFrame()}, 6)
			s.Drain(batch, w.Quiet(rtmpQuiet))
		case "more":
			rtmpApply(t, srv, key, seq[2:])
			edgeMore(s, i-3)
		default:
			rtmpBatch(t, s, batch)
		}
		if s.Err() != nil {
			t.Fatal(s.Err())
		}
		info := shellAPI(t, srv, "getMediaInfo", edgeQuery(name)...)
		out = append(out, []any{batch, s.Closed(), len(edgeSessions(t, srv)), info["totalBytes"]})
		if s.Closed() {
			break
		}
	}
	return out
}

// TestRTMPEdgeEarly 同时覆盖先直通和先重封装两种建流方式，固定开关用于排除输入本身的问题。
func TestRTMPEdgeEarly(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "在首批配置到达前切换直通", Start: harness.StartOptions{EnableRTMPS: true}})
	c.Doc("每批关闭状态、会话数和源字节", func(srv harness.Server) (any, error) {
		rtmpApply(t, srv, "protocol.enable_hls", "0", "protocol.enable_rtsp", "0", "protocol.enable_fmp4", "0", "protocol.enable_ts", "0")
		out := map[string][]any{}
		for _, secure := range []bool{false, true} {
			for _, seq := range []string{"101", "011", "111", "000"} {
				shellWaitFor(t, "旧连接释放", func() bool { return len(edgeSessions(t, srv)) == 0 })
				out[fmt.Sprintf("%t/%s", secure, seq)] = edgeEarly(t, srv, secure, seq)
			}
		}
		return out, nil
	})
}

// edgeCache 统计播放命令响应和后续缓存里的全部音视频包，避免漏掉和播放状态同时到达的配置。
func edgeCache(t *testing.T, srv harness.Server, secure bool, name string) [2]int {
	s := edgeDial(t, srv, secure, name, true)
	defer s.Close()
	s.Drain("cache", w.Quiet(rtmpQuiet))
	if s.Closed() || s.Err() != nil {
		t.Fatalf("接收缓存失败，关闭=%v，错误=%v", s.Closed(), s.Err())
	}
	var counts [2]int
	// 仅遍历开播阶段的少量消息，按音频、视频分别计数。
	for _, phase := range s.Result()["phases"].([]map[string]any) {
		messages, _ := phase["messages"].([]any)
		for _, item := range messages {
			switch item.(map[string]any)["type"].(uint8) {
			case w.TypeAudio:
				counts[0]++
			case w.TypeVideo:
				counts[1]++
			}
		}
	}
	return counts
}

// edgeWindow 在元数据、视频配置、音频配置和首个关键帧四处分别取开关，区分先前配置属于哪个来源。
func edgeWindow(t *testing.T, srv harness.Server, secure bool, seq string) []any {
	const key = "rtmp.directProxy"
	name := fmt.Sprintf("window%t%s", secure, seq)
	rtmpApply(t, srv, key, seq[:1])
	s := edgeDial(t, srv, secure, name, false)
	defer s.Close()
	rtmpBatch(t, s, "meta")
	rtmpApply(t, srv, key, seq[1:2])
	s.Send(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Payload: w.H264Config()}, 7)
	s.Drain("video", w.Quiet(rtmpQuiet))
	rtmpApply(t, srv, key, seq[2:3])
	s.Send(w.Msg{Type: w.TypeAudio, Stream: w.MediaStream, Payload: w.AACConfig()}, 6)
	s.Drain("audio", w.Quiet(rtmpQuiet))
	rtmpApply(t, srv, key, seq[3:])
	rtmpBatch(t, s, "key")
	info := shellAPI(t, srv, "getMediaInfo", edgeQuery(name)...)
	cache := edgeCache(t, srv, secure, name)
	s.Send(w.Msg{Type: w.TypeAudio, Stream: w.MediaStream, Timestamp: edgeStepMS, Payload: w.AACFrame()}, 6)
	s.Drain("first", w.Quiet(rtmpQuiet))
	if s.Err() != nil {
		t.Fatal(s.Err())
	}
	after := shellAPI(t, srv, "getMediaInfo", edgeQuery(name)...)
	return []any{info["totalBytes"], cache, s.Closed(), after["totalBytes"]}
}

// TestRTMPEdgeWindow 在第一帧之后立即播放，校验直通来源只暴露开关打开时到达的配置帧。
func TestRTMPEdgeWindow(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "在配置帧之间切换直通并播放", Start: harness.StartOptions{EnableRTMPS: true}})
	c.Doc("首帧字节、音视频缓存包数、首音频后关闭状态和字节", func(srv harness.Server) (any, error) {
		rtmpApply(t, srv, "protocol.enable_hls", "0", "protocol.enable_rtsp", "0", "protocol.enable_fmp4", "0", "protocol.enable_ts", "0")
		out := map[string][]any{}
		for _, secure := range []bool{false, true} {
			for _, seq := range []string{"0001", "0111", "1111", "0011", "0101", "1001"} {
				shellWaitFor(t, "旧连接释放", func() bool { return len(edgeSessions(t, srv)) == 0 })
				out[fmt.Sprintf("%t/%s", secure, seq)] = edgeWindow(t, srv, secure, seq)
			}
		}
		return out, nil
	})
}

// edgeFirstPackets 把播放应答中夹带的配置和随后收到的首批包一起比对，保留完整 AMF、负载长度与媒体顺序。
func edgeFirstPackets(t *testing.T, srv harness.Server, secure bool, name string) []any {
	s := edgeDial(t, srv, secure, name, true)
	defer s.Close()
	s.Drain("cache", w.Quiet(rtmpQuiet))
	if s.Closed() || s.Err() != nil {
		t.Fatalf("首播失败，关闭=%v，错误=%v", s.Closed(), s.Err())
	}
	var out []any
	// 只遍历本次开播的控制应答、元数据和首个 GOP，通常不到十条。
	for _, phase := range s.Result()["phases"].([]map[string]any) {
		messages, _ := phase["messages"].([]any)
		for _, item := range messages {
			m := item.(map[string]any)
			switch m["type"].(uint8) {
			case w.TypeData, w.TypeAudio, w.TypeVideo:
				out = append(out, m)
			}
		}
	}
	return out
}

// edgeMetadata 在首个媒体源出现时接入播放器，按实际产生顺序区分原包直通和重封装的元数据。
// omitMeta 为真时推流端不发 onMetaData，只在第一位开关处切换直通，其余批次照常发送。
func edgeMetadata(t *testing.T, srv harness.Server, secure bool, seq string, omitMeta bool) []any {
	const key = "rtmp.directProxy"
	name := fmt.Sprintf("metadata%t%s", secure, seq)
	rtmpApply(t, srv, key, seq[:1])
	s := edgeDial(t, srv, secure, name, false)
	defer s.Close()
	var out []any
	played := false
	for i, batch := range []string{"meta", "config", "key", "audio"} {
		rtmpApply(t, srv, key, seq[i:i+1])
		if batch == "meta" && omitMeta {
			continue
		}
		if batch == "audio" {
			s.Send(w.Msg{Type: w.TypeAudio, Stream: w.MediaStream, Timestamp: edgeStepMS, Payload: w.AACFrame()}, 6)
			s.Drain(batch, w.Quiet(rtmpQuiet))
		} else {
			rtmpBatch(t, s, batch)
		}
		if s.Err() != nil {
			t.Fatal(s.Err())
		}
		info := shellAPI(t, srv, "getMediaInfo", edgeQuery(name)...)
		out = append(out, []any{batch, s.Closed(), info["totalBytes"]})
		if !played && !s.Closed() && info["totalBytes"] != nil {
			out = append(out, edgeFirstPackets(t, srv, secure, name))
			played = true
		}
	}
	if !played {
		t.Fatal("未取得可播放的媒体源")
	}
	return out
}

// TestRTMPEdgeMetadata 对照开关恒定、首包前切换和切回重封装，防止建流初值替代真正发送包的来源。
func TestRTMPEdgeMetadata(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "在推流期间切换直通并检查首播元数据", Start: harness.StartOptions{EnableRTMPS: true}})
	c.Doc("各批字节、推流状态与首播 AMF 和媒体包", func(srv harness.Server) (any, error) {
		rtmpApply(t, srv, "protocol.enable_hls", "0", "protocol.enable_rtsp", "0", "protocol.enable_fmp4", "0", "protocol.enable_ts", "0")
		out := map[string][]any{}
		for _, secure := range []bool{false, true} {
			for _, seq := range []string{"1111", "0111", "0011", "1011", "0100", "0000"} {
				shellWaitFor(t, "旧连接释放", func() bool { return len(edgeSessions(t, srv)) == 0 })
				out[fmt.Sprintf("%t/%s", secure, seq)] = edgeMetadata(t, srv, secure, seq, false)
			}
		}
		return out, nil
	})
}

// TestRTMPEdgeNoMetadata 推流端省略 onMetaData，对照开关恒定、首包前切换和切回重封装时的首播 AMF、配置和媒体包字节。
func TestRTMPEdgeNoMetadata(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "在推流期间切换直通并检查省略元数据时的首播应答", Start: harness.StartOptions{EnableRTMPS: true}})
	c.Doc("各批字节、推流状态与首播 AMF 和媒体包", func(srv harness.Server) (any, error) {
		rtmpApply(t, srv, "protocol.enable_hls", "0", "protocol.enable_rtsp", "0", "protocol.enable_fmp4", "0", "protocol.enable_ts", "0")
		out := map[string][]any{}
		for _, secure := range []bool{false, true} {
			for _, seq := range []string{"1111", "0111", "0011", "1011", "0100", "0000"} {
				shellWaitFor(t, "旧连接释放", func() bool { return len(edgeSessions(t, srv)) == 0 })
				out[fmt.Sprintf("%t/%s", secure, seq)] = edgeMetadata(t, srv, secure, seq, true)
			}
		}
		return out, nil
	})
}
