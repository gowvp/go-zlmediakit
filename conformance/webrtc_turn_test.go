package conformance

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/pion/turn/v5"
)

// rtcAllocate 让两个独立客户端走完整的质询和分配流程，避免仅靠 STUN 响应判定 TURN 可用。
func rtcAllocate(t *testing.T, addr string) net.PacketConn {
	t.Helper()
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = conn.Close() // 尽力清理：关闭本轮客户端
	})
	client, err := turn.NewClient(&turn.ClientConfig{TURNServerAddr: addr, Username: "rtc14", Password: "rtc14secret", Conn: conn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	if err = client.Listen(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), rtcDeadline)
	defer cancel()
	relay, err := client.AllocateWithContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = relay.Close() // 尽力清理：归还本轮分配
	})
	return relay
}

// TestWebRTCTURN 在同一台隔离服务器内中继，回包必须来自另一条实际分配的地址。
func TestWebRTCTURN(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "开启隔离 TURN，分配两个中继地址", Start: harness.StartOptions{EnableTURN: true, ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("rtc", "iceUfrag", "rtc14"), hlsOverlay("rtc", "icePwd", "rtc14secret"),
	}}})
	addr := harness.ServerAddr(c.Server(), c.Server().Ports().RTCUDP)
	a, b := rtcAllocate(t, addr), rtcAllocate(t, addr)
	if _, err := a.WriteTo([]byte("permission"), b.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	if _, err := b.WriteTo([]byte("relay"), a.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	if err := a.SetReadDeadline(time.Now().Add(rtcDeadline)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	n, from, err := a.ReadFrom(buf)
	if err != nil || from.String() != b.LocalAddr().String() || string(buf[:n]) != "relay" {
		t.Fatal(err, from, a.LocalAddr(), b.LocalAddr())
	}
	whipDoc(c, "TURN", string(buf[:n]))
}
