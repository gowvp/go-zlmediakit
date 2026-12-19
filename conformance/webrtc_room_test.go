package conformance

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/gowvp/go-zlmediakit/conformance/harness"
	pion "github.com/pion/webrtc/v4"
)

// roomCase 用同进程的信令端口接收 Keeper 注册，让容器和本机使用相同回环地址。
func roomCase(t *testing.T) *harness.Case {
	t.Helper()
	return harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "注册信令房间", Start: harness.StartOptions{EnableSignaling: true, ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtc", "externIP", "127.0.0.1")}}})
}

// roomDoc 保留所有字段，只替换测试台每次分配的动态端口。
func roomDoc(c *harness.Case, name string, response map[string]any) {
	key := "127.0.0.1:" + strconv.Itoa(c.Server().Ports().Shell)
	normalize := func(item any) {
		if m, ok := item.(map[string]any); ok && m["room_key"] == key {
			m["room_key"] = "127.0.0.1:<port>"
		}
	}
	normalize(response["data"])
	if list, ok := response["data"].([]any); ok {
		for _, item := range list {
			normalize(item)
		}
	}
	c.Doc(name, func(harness.Server) (any, error) { return response, nil })
}

// TestRTCRoomKeeper 让 Keeper 真正注册到同一服务，核对两端的列表和注销结果。
func TestRTCRoomKeeper(t *testing.T) {
	c := roomCase(t)
	port := strconv.Itoa(c.Server().Ports().Shell)
	kv := []string{"server_host", "127.0.0.1", "server_port", port, "room_id", "room15", "ssl", "0"}
	for _, name := range []string{"add", "again"} {
		result := rtpQuery(t, c, "addWebrtcRoomKeeper", kv...)
		if result["code"] != float64(0) {
			t.Fatal(result)
		}
		roomDoc(c, name, result)
	}
	roomDoc(c, "keepers", rtpQuery(t, c, "listWebrtcRoomKeepers"))
	roomDoc(c, "rooms", rtpQuery(t, c, "listWebrtcRooms"))
	for _, name := range []string{"delete", "missing"} {
		roomDoc(c, name, rtpQuery(t, c, "delWebrtcRoomKeeper", "room_key", "127.0.0.1:"+port))
	}
	roomDoc(c, "empty", rtpQuery(t, c, "listWebrtcRoomKeepers"))
}

// TestRTCSignaling 从外部直接发送 WebSocket 帧，校验注册冲突和断开清理，防止自测双方使用同一错误格式。
func TestRTCSignaling(t *testing.T) {
	c := roomCase(t)
	ctx, cancel := context.WithTimeout(t.Context(), rtcDeadline)
	defer cancel()
	for _, name := range []string{"register", "conflict"} {
		conn, _, err := websocket.Dial(ctx, fmt.Sprintf("ws://127.0.0.1:%d/signaling", c.Server().Ports().Shell), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.CloseNow() // 尽力清理：释放信令连接
		if err = wsjson.Write(ctx, conn, map[string]string{"class": "request", "method": "register", "transaction_id": "tx15", "room_id": "alpha"}); err != nil {
			t.Fatal(err)
		}
		var result map[string]any
		if err = wsjson.Read(ctx, conn, &result); err != nil {
			t.Fatal(err)
		}
		roomDoc(c, name, result)
	}
	roomDoc(c, "active", rtpQuery(t, c, "listWebrtcRooms"))
}

// TestRTCDataChannel 使用播放的真实 ICE 和 DTLS 连接，检查文本、分片二进制和按流广播。
func TestRTCDataChannel(t *testing.T) {
	for _, echo := range []string{"0", "1"} {
		t.Run(echo, func(t *testing.T) {
			c := rtcCase(t, nil, hlsOverlay("rtc", "datachannel_echo", echo), hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("general", "wait_add_track_ms", "0"))
			rtcPublisher(t, c)
			dc, received := rtcMessagePeer(t, c)
			rtcWaitReaders(t, c, 1)
			if dc != nil {
				rtcCheckEcho(t, dc, received, echo)
			}
			args := append(hlsStreamKV("rtsp", "rtc18"), "msg", "broadcast15")
			res := rtpQuery(t, c, "broadcastMessage", args...)
			roomDoc(c, "broadcast", res)
			if dc != nil {
				rtcExpectMessage(t, received, true, []byte("broadcast15"))
			}
		})
	}
}

// rtcMessagePeer 在提交 offer 前创建数据通道，让媒体与 SCTP 一起协商。
func rtcMessagePeer(t *testing.T, c *harness.Case) (*pion.DataChannel, <-chan pion.DataChannelMessage) {
	t.Helper()
	pc, dc, ready, received := rtcDataOffer(t)
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	ans, err := rtcOffer(c.Server(), rtcOrderExtmaps(offer.SDP))
	if err != nil {
		t.Fatal(err)
	}
	raw, ok := ans["sdp"].(string)
	if !ok {
		t.Fatal(ans)
	}
	// 固定镜像未编译 usrsctp，Sdp.cpp:1887 以端口 0 拒绝数据通道。两端共同对照广播接口，Go 版还要验证真实投递。
	oracle := c.Server().Target() == harness.TargetOracle
	port := c.Server().Ports().RTCUDP
	if oracle {
		port = 0
	}
	if !strings.Contains(raw, fmt.Sprintf("m=application %d UDP/DTLS/SCTP webrtc-datachannel", port)) {
		t.Fatal("数据通道协商结果不符合构建能力")
	}
	if err = pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: raw}); err != nil {
		t.Fatal(err)
	}
	if oracle {
		return nil, nil
	}
	select {
	case <-ready:
	case <-time.After(rtcDeadline):
		t.Fatal("未建立数据通道", pc.ConnectionState())
	}
	return dc, received
}

// rtcExpectMessage 同时断言消息类型和每个字节，不能把文本与二进制混用。
func rtcExpectMessage(t *testing.T, received <-chan pion.DataChannelMessage, text bool, want []byte) {
	t.Helper()
	select {
	case msg := <-received:
		if msg.IsString != text || !bytes.Equal(msg.Data, want) {
			t.Fatalf("消息类型或内容错误 text=%v 长度=%d", msg.IsString, len(msg.Data))
		}
	case <-time.After(rtcDeadline):
		t.Fatal("没有收到数据通道消息")
	}
}

// rtcCheckEcho 覆盖长消息分片和开关，关闭时下一条收到的必须是广播。
func rtcCheckEcho(t *testing.T, dc *pion.DataChannel, received <-chan pion.DataChannelMessage, echo string) {
	payload := bytes.Repeat([]byte{0, 128, 255}, 2048)
	if err := dc.SendText("你好"); err != nil {
		t.Fatal(err)
	}
	if err := dc.Send(payload); err != nil {
		t.Fatal(err)
	}
	if echo == "1" {
		rtcExpectMessage(t, received, true, []byte("你好"))
		rtcExpectMessage(t, received, false, payload)
	}
}

// rtcDataOffer 在协商前绑定数据回调，避免丢掉通道刚打开时收到的消息。
func rtcDataOffer(t *testing.T) (*pion.PeerConnection, *pion.DataChannel, <-chan struct{}, <-chan pion.DataChannelMessage) {
	t.Helper()
	var se pion.SettingEngine
	se.SetIncludeLoopbackCandidate(true)
	se.SetNetworkTypes([]pion.NetworkType{pion.NetworkTypeUDP4})
	pc, err := pion.NewAPI(pion.WithSettingEngine(se)).NewPeerConnection(pion.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pc.Close(); err != nil {
			t.Error(err)
		}
	})
	rtcReceiveCodec(t, pc, pion.MimeTypeH264)
	dc, err := pc.CreateDataChannel("test", nil)
	if err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	received := make(chan pion.DataChannelMessage, 4)
	dc.OnOpen(func() { close(ready) })
	dc.OnMessage(func(m pion.DataChannelMessage) { received <- m })
	return pc, dc, ready, received
}

// 允许超长：一次完整的呼叫和离开需要在同一个上下文里按顺序检查两侧的消息。
// TestRTCSignalingCall 观察两个独立房间之间的呼叫与响应，确保列表反映真实成员关系。
func TestRTCSignalingCall(t *testing.T) {
	c := roomCase(t)
	ctx, cancel := context.WithTimeout(t.Context(), rtcDeadline)
	defer cancel()
	host := rtcRoomClient(t, c, ctx, "host")
	visitor := rtcRoomClient(t, c, ctx, "visitor")
	offer := map[string]string{"method": "call", "class": "request", "room_id": "host", "guest_id": "guest", "transaction_id": "tx15", "vhost": "v", "app": "live", "stream": "test", "type": "play", "sdp": "offer"}
	if err := wsjson.Write(ctx, visitor, offer); err != nil {
		t.Fatal(err)
	}
	var msg map[string]any
	if err := wsjson.Read(ctx, host, &msg); err != nil {
		t.Fatal(err)
	}
	roomDoc(c, "call", msg)
	offer["class"] = "accept"
	offer["sdp"] = "answer"
	if err := wsjson.Write(ctx, host, offer); err != nil {
		t.Fatal(err)
	}
	var response map[string]any
	if err := wsjson.Read(ctx, visitor, &response); err != nil {
		t.Fatal(err)
	}
	roomDoc(c, "answer", response)
	roomDoc(c, "joined", rtpQuery(t, c, "listWebrtcRooms"))
	if err := visitor.CloseNow(); err != nil {
		t.Fatal(err)
	}
	var bye map[string]any
	if err := wsjson.Read(ctx, host, &bye); err != nil {
		t.Fatal(err)
	}
	// 服务端主动断开通知会新生成 32 位事务号。
	if id, ok := bye["transaction_id"].(string); !ok || len(id) != 32 {
		t.Fatal(bye)
	}
	bye["transaction_id"] = "<id>"
	roomDoc(c, "bye", bye)
	roomDoc(c, "left", rtpQuery(t, c, "listWebrtcRooms"))
}

// rtcRoomClient 注册独立连接，测试结束时关闭，避免房间占用影响后续用例。
func rtcRoomClient(t *testing.T, c *harness.Case, ctx context.Context, id string) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.Dial(ctx, fmt.Sprintf("ws://127.0.0.1:%d/signaling", c.Server().Ports().Shell), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = conn.CloseNow() // 尽力清理：测试可能已主动断开
	})
	if err = wsjson.Write(ctx, conn, map[string]string{"class": "request", "method": "register", "transaction_id": "tx15", "room_id": id}); err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err = wsjson.Read(ctx, conn, &result); err != nil || result["class"] != "accept" {
		t.Fatal(err, result)
	}
	return conn
}
