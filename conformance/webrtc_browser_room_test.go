package conformance

import (
	"fmt"
	"slices"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// 允许超长：入会、断开和同名重入共用一对浏览器，需要按事件顺序核对主持人和访客。
// TestRTCBrowserRoom 两个独立 Chrome 同时播放，房间用于端到端呼叫，播放连接负责接收服务端广播。
func TestRTCBrowserRoom(t *testing.T) {
	c := chromeCase(t, true)
	s := c.Server()
	turn := harness.StartServer(t, harness.StartOptions{EnableTURN: true, ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("rtc", "iceUfrag", "rtc14"), hlsOverlay("rtc", "icePwd", "rtc14secret"),
	}})
	host, visitor := openChrome(t), openChrome(t)
	stop := browserPublish(t, s, "room", false)
	other := browserPublish(t, s, "other", false)
	host.play(t, s, "room", 0)
	visitor.play(t, s, "room", 0)
	for _, b := range []*rtcChrome{host, visitor} {
		b.observe(t, func(v chromeStats) bool {
			return v.Frames >= chromeMinFrames && (s.Target() == harness.TargetOracle || v.Channel == "open")
		})
	}
	host.eval(t, fmt.Sprintf("register(%d,'host',%d)", s.Ports().Shell, turn.Ports().RTCUDP), nil)
	join := fmt.Sprintf("register(%d,'visitor',%d)", s.Ports().Shell, turn.Ports().RTCUDP)
	visitor.eval(t, join, nil)
	visitor.eval(t, "startCall()", nil)
	host.expectPeer(t, "visitor")
	visitor.expectPeer(t, "host:visitor")
	roomDoc(c, "joined", rtpQuery(t, c, "listWebrtcRooms"))
	browserBroadcast(t, c, "other", "isolated")
	browserBroadcast(t, c, "room", "together")
	first := host.expectBroadcast(t, c, "host", "together")
	visitor.expectBroadcast(t, c, "visitor", "together")
	visitor.eval(t, "signal.close();peer.close();pc.close()", nil)
	host.expectLeave(t, c)
	browserBroadcast(t, c, "room", "alone")
	host.expectBroadcast(t, c, "remaining", "together", "alone")
	host.observe(t, func(v chromeStats) bool { return v.Frames > first.Frames })
	visitor.eval(t, join, nil)
	visitor.eval(t, "signal.close();peer.close()", nil)
	host.eval(t, "signal.close();peer.close();pc.close()", nil)
	shellWaitFor(t, "两个房间注销", func() bool {
		r := shellAPI(t, s, "listWebrtcRooms")
		return r["code"] == float64(0) && r["data"] == nil
	})
	other()
	stop()
}

// expectPeer 等待真正的数据通道往返，房间的注册应答和在线列表都不能证明两端已经互通。
func (b *rtcChrome) expectPeer(t *testing.T, want string) {
	t.Helper()
	shellWaitFor(t, "房间消息 "+want, func() bool {
		var fields []string
		b.eval(t, "[roomReply,peer.connectionState,peer.iceConnectionState]", &fields)
		if fields[1] == "failed" {
			t.Fatal("房间媒体连接失败", fields)
		}
		got := fields[0]
		if got != "" && got != want {
			t.Fatal("房间消息错误", got)
		}
		if got != want {
			return false
		}
		var path []string
		b.eval(t, "[peer.sctp.transport.iceTransport.getSelectedCandidatePair().local.type,peer.sctp.transport.iceTransport.getSelectedCandidatePair().remote.type]", &path)
		if !slices.Equal(path, []string{"relay", "relay"}) {
			t.Fatal("未选中双向中继", path)
		}
		t.Log("房间回传", got, path)
		return true
	})
}

// browserBroadcast 两路都使用存在的媒体源，避免将查不到流误当成已经隔离广播。
func browserBroadcast(t *testing.T, c *harness.Case, stream, msg string) {
	t.Helper()
	r := rtpQuery(t, c, "broadcastMessage", "vhost", "__defaultVhost__", "schema", "rtsp", "app", "live", "stream", stream, "msg", msg)
	if r["code"] != float64(0) {
		t.Fatal(r)
	}
	roomDoc(c, msg, r)
}

// expectBroadcast 官方镜像的 SCTP 被拒绝，Go 版则必须按顺序精确收到本流消息，不能混入其他流或重复项。
func (b *rtcChrome) expectBroadcast(t *testing.T, c *harness.Case, name string, want ...string) chromeStats {
	t.Helper()
	oracle := c.Server().Target() == harness.TargetOracle
	v := b.observe(t, func(v chromeStats) bool { return oracle || len(v.Messages) >= len(want) })
	if oracle {
		if v.Channel == "open" || len(v.Messages) != 0 {
			t.Fatal("官方版拒绝通道后不应收到广播", v)
		}
	} else if v.Channel != "open" || !slices.Equal(v.Messages, want) {
		t.Fatal("广播隔离失败", v)
	}
	b.snapshot(t, c, name)
	return v
}

// expectLeave 核对离开通知和剩余成员，防止访客掉线导致主持端被一起删除。
func (b *rtcChrome) expectLeave(t *testing.T, c *harness.Case) {
	t.Helper()
	var bye map[string]any
	shellWaitFor(t, "来宾离开", func() bool {
		b.eval(t, "bye", &bye)
		return bye != nil
	})
	if bye["guest_id"] != "guest" || bye["room_id"] != "host" || bye["reason"] != "peer unregister" {
		t.Fatal(bye)
	}
	roomDoc(c, "left", rtpQuery(t, c, "listWebrtcRooms"))
}
