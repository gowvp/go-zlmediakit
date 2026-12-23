package conformance

import (
	"encoding/binary"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

// TestRTSPLivePause 验证对直播流（非点播）发送 PAUSE 时与官方版行为一致：
// 1. 服务端回复 200 OK；
// 2. 媒体流不中断，PAUSE 期间 RTP 媒体包照常发送；
// 3. 再次发送 PLAY 时，服务端回复 200 OK，媒体流持续输出。
// 允许超长：需要完整覆盖 TCP 与 UDP 两种传输模式下的 PLAY/PAUSE/PLAY 完整生命周期。
func TestRTSPLivePause(t *testing.T) {
	srv := harness.StartServer(t, harness.StartOptions{})
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)

	for _, mode := range []string{"tcp", "udp"} {
		t.Run(mode, func(t *testing.T) {
			streamName := "livepause_" + mode
			pub := openReportPeerCustom(t, addr, "tcp", true, streamName)
			stop := pub.stream()
			defer stop()

			view := openReportPeerCustom(t, addr, mode, false, streamName)
			waitReader(t, srv, streamName)

			// 验证首次 PLAY 正常出包
			verifyPackets(t, view, mode, 5, 2*time.Second)

			// 发送 PAUSE，必须返回 200 OK
			r := view.request("PAUSE", "")
			if r.Status != 200 {
				t.Fatalf("PAUSE 返回状态码 %d != 200", r.Status)
			}

			// PAUSE 期间直播流不停止发送，必须继续收到媒体包
			verifyPackets(t, view, mode, 10, 2*time.Second)

			// 再次发送 PLAY，必须返回 200 OK
			r = view.request("PLAY", "")
			if r.Status != 200 {
				t.Fatalf("再次 PLAY 返回状态码 %d != 200", r.Status)
			}

			// 验证再次 PLAY 后持续出包
			verifyPackets(t, view, mode, 5, 2*time.Second)

			view.request("TEARDOWN", "")
			pub.request("TEARDOWN", "")

			if mode == "udp" && srv.Target() == harness.TargetGo {
				view.rebind()
			}
		})
	}
}

// verifyPackets 验证在指定超时内收到至少 count 个媒体包。
func verifyPackets(t *testing.T, p *reportPeer, mode string, count int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	received := 0
	buf := make([]byte, 2048)

	for received < count {
		rem := time.Until(deadline)
		if rem <= 0 {
			t.Fatalf("在 %v 内仅收到 %d 个媒体包，期望至少 %d 个 (mode=%s)", timeout, received, count, mode)
		}

		if mode == "tcp" {
			frame, err := p.c.ReadFrame(rem)
			if err != nil {
				t.Fatalf("TCP 读帧错误: %v", err)
			}
			if frame.Channel == 2 { // RTP 通道
				received++
			}
		} else {
			_ = p.udp[0].SetReadDeadline(time.Now().Add(rem)) // 尽力清理：设置读取超时
			n, err := p.udp[0].Read(buf)
			if err != nil {
				t.Fatalf("UDP 读包错误: %v", err)
			}
			if n > 12 { // RTP 头至少 12 字节
				received++
			}
		}
	}
}

// openReportPeerCustom 允许指定 stream 名打开推拉流 peer。
func openReportPeerCustom(t *testing.T, addr, mode string, publish bool, stream string) *reportPeer {
	c, err := rtspwire.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	p := &reportPeer{t: t, c: c, url: "rtsp://" + addr + "/live/" + stream}
	t.Cleanup(func() {
		_ = c.Close() // 尽力清理：释放连接
	})
	if publish {
		p.request("ANNOUNCE", reportSDP, [2]string{"Content-Type", "application/sdp"})
	} else {
		p.request("DESCRIBE", "", [2]string{"Accept", "application/sdp"})
	}
	p.setup(mode)
	if publish {
		p.request("RECORD", "")
	} else {
		if mode == "udp" {
			p.send(0, []byte{0})
			p.send(1, binary.BigEndian.AppendUint32([]byte{0x80, 201, 0, 1}, 42))
			p.request("OPTIONS", "")
		}
		p.request("PLAY", "")
	}
	return p
}

// TestRTSPLivePause_BurstNoReply 验证有限突发推流（发完即停）在 PAUSE 后再次发 PLAY 时，
// 因为等待下一个 RTP 包到达，服务端不会立即回复，超时读不到 200 OK，对齐官方行为。
func TestRTSPLivePause_BurstNoReply(t *testing.T) {
	srv := harness.StartServer(t, harness.StartOptions{})
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	streamName := "livepause_burst"

	pub := openReportPeerCustom(t, addr, "tcp", true, streamName)
	for seq := uint16(1); seq <= 10; seq++ {
		if err := pub.audio(seq); err != nil {
			t.Fatal(err)
		}
	}

	view := openReportPeerCustom(t, addr, "tcp", false, streamName)
	waitReader(t, srv, streamName)

	r := view.request("PAUSE", "")
	if r.Status != 200 {
		t.Fatalf("PAUSE 状态码错误: %d", r.Status)
	}

	view.seq++
	if err := view.c.Write(rtspwire.Request("PLAY", view.url, view.seq, [][2]string{{"Session", view.id}}, "")); err != nil {
		t.Fatal(err)
	}
	_, err := view.c.ReadControl(500 * time.Millisecond)
	if err == nil {
		t.Fatal("有限突发停止推流后，再次发 PLAY 不应立即收到响应")
	}

	// 此时 PLAY 虽未回应，但会话请求循环不被阻塞，后续 TEARDOWN 必须能正常收到 200 回复
	teardownResp := view.request("TEARDOWN", "")
	if teardownResp.Status != 200 {
		t.Fatalf("卡住的 PLAY 不应阻塞后续 TEARDOWN，实际状态码: %d", teardownResp.Status)
	}

	pub.request("TEARDOWN", "")
}
