package conformance

import (
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// 先完全中断单向媒体，再按每 100ms 的预算限流到 160kbps。上下行控制包始终放行。
	browserBlackout   = 500 * time.Millisecond
	browserWindow     = 100 * time.Millisecond
	browserBudget     = 2000
	browserCongestion = 2 * time.Second
	// 持续收流跨过默认的 rtc.timeoutSec=15，另核对最后一整组关键帧。
	browserHoldMS = 16000
)

// browserLink 仅限制指定会话的单向媒体，避免修改系统网络或影响其他连接。
type browserLink struct {
	filter                       func(fromServer bool, packet []byte) bool
	uplink                       bool
	port                         int
	start                        atomic.Pointer[time.Time]
	burst, limited, passed, twcc atomic.Int64
	window                       time.Time
	bytes                        int
}

// newBrowserLink 独占回环 UDP 端口，关闭后等转发协程退出，避免后续用例复用时串包。
func newBrowserLink(t *testing.T, s harness.Server, uplink bool) *browserLink {
	return observedBrowserLink(t, s, uplink, func([]byte) {})
}

// observedBrowserLink 允许观察客户端收到的下行包头；在转发前设置回调，避免并发改写。
func observedBrowserLink(t *testing.T, s harness.Server, uplink bool, observe func([]byte)) *browserLink {
	return startBrowserLink(t, s, &browserLink{uplink: uplink, filter: func(fromServer bool, p []byte) bool {
		if fromServer {
			observe(p)
		}
		return false
	}})
}

// startBrowserLink 在转发开始前装好观察和丢包策略，避免并发修改正在使用的回调。
func startBrowserLink(t *testing.T, s harness.Server, link *browserLink) *browserLink {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	link.port = conn.LocalAddr().(*net.UDPAddr).Port
	server := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(s.Ports().RTCUDP))
	done := make(chan error, 1)
	go func() { done <- link.forward(conn, server) }()
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	})
	return link
}

// forward 只接受首个回环客户端与指定服务端，按明文包头区分控制包和媒体包，每包 O(1)。
func (l *browserLink) forward(conn *net.UDPConn, server netip.AddrPort) error {
	var client netip.AddrPort
	buf := make([]byte, 65536)
	for {
		n, src, err := conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			return err
		}
		if n < 2 || !src.Addr().IsLoopback() {
			continue
		}
		dst := server
		if src == server {
			if !client.IsValid() {
				continue
			}
			dst = client
		} else {
			if !client.IsValid() {
				client = src
			}
			if src != client {
				continue
			}
		}
		if l.filter(src == server, buf[:n]) {
			continue
		}
		if buf[0]>>6 == 2 && (src == server) == l.uplink && buf[1] == 205 && buf[0]&31 == 15 {
			l.twcc.Add(1)
		}
		if buf[0]>>6 == 2 && (src == server) != l.uplink && buf[1]&127 >= 96 && l.drop(n) {
			continue
		}
		if _, err = conn.WriteToUDPAddrPort(buf[:n], dst); err != nil {
			return err
		}
	}
}

// drop 先制造整段缺口，再限制每个窗口的总字节数，记录两个阶段确实发生的丢包。
func (l *browserLink) drop(n int) bool {
	start := l.start.Load()
	if start == nil {
		return false
	}
	now := time.Now()
	elapsed := now.Sub(*start)
	if elapsed < browserBlackout {
		l.burst.Add(1)
		return true
	}
	if elapsed >= browserBlackout+browserCongestion {
		return false
	}
	return l.overBudget(now, n)
}

// overBudget 为独立限流和中断后限流复用同一个窗口，方便比较两组真实发送结果。
func (l *browserLink) overBudget(now time.Time, n int) bool {
	if now.Sub(l.window) >= browserWindow {
		l.window, l.bytes = now, 0
	}
	if l.bytes+n > browserBudget {
		l.limited.Add(1)
		return true
	}
	l.bytes += n
	l.passed.Add(1)
	return false
}

// TestRTCBrowserNetwork 连续两次使用同一流名，先确认旧会话清理，再要求新连接重新解码音视频。
func TestRTCBrowserNetwork(t *testing.T) {
	c := chromeCase(t, false)
	s := c.Server()
	b := openChrome(t)
	var prev string
	for i := range 2 {
		stop := browserPublish(t, s, "network", true)
		link := newBrowserLink(t, s, false)
		loc := b.play(t, s, "network", link.port)
		if loc == prev {
			t.Fatal("重连复用了旧会话")
		}
		prev = loc
		b.observe(t, func(v chromeStats) bool {
			return v.Frames >= chromeMinFrames && v.Samples > 0 && v.Energy > 0 && v.Peak > 0 && v.Rate == 48000 && v.Codec == "video/H264" && v.Audio == "audio/opus"
		})
		if i == 0 {
			link.impair(t, b)
		}
		b.snapshot(t, c, "whep-"+strconv.Itoa(i))
		status, body, next := whipRequest(t, loc, "")
		if status != 200 || next != "" {
			t.Fatal(status, body)
		}
		whipDoc(c, "delete", []any{status, body})
		b.eval(t, "pc.close()", nil)
		shellWaitFor(t, "播放人数归零", func() bool {
			info := shellAPI(t, s, "getMediaInfo", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", "network")
			return info["readerCount"] == float64(0)
		})
		stop()
	}
}

// impair 解除拥塞后再取一次基准，必须在此之后解码新的关键帧与非静音音轨，避免把旧缓存计入恢复。
func (l *browserLink) impair(t *testing.T, b *rtcChrome) {
	start := time.Now()
	l.start.Store(&start)
	base := b.observe(t, func(v chromeStats) bool { return time.Since(start) >= browserBlackout+browserCongestion })
	t.Logf("UDP 中断丢包 %d，限速丢包 %d，限速放行 %d", l.burst.Load(), l.limited.Load(), l.passed.Load())
	if l.burst.Load() == 0 || l.limited.Load() == 0 || l.passed.Load() == 0 {
		t.Fatal("网络波动未生效")
	}
	after := b.observe(t, func(v chromeStats) bool {
		return v.Keys > base.Keys && v.Frames >= base.Frames+chromeMinFrames && v.Samples > base.Samples && v.Energy > base.Energy && v.Peak > 0
	})
	if after.Nack == 0 || after.Retransmitted == 0 {
		t.Fatal("浏览器未发出 NACK 或未收到重传")
	}
	t.Log("恢复后 TWCC 反馈包", l.twcc.Load())
	b.observe(t, func(v chromeStats) bool {
		return v.MS >= browserHoldMS && v.Keys > after.Keys && v.Frames > after.Frames && v.Samples > after.Samples
	})
}

type browserUplink struct {
	BPS, Target  float64
	Frames, Nack int
}

// TestRTCBrowserCongestion 将同源视频经浏览器发回 WHIP，用反馈包和发送端带宽统计核验真实拥塞响应。
func TestRTCBrowserCongestion(t *testing.T) {
	c := chromeCase(t, false)
	s := c.Server()
	b := openChrome(t)
	stop := browserPublish(t, s, "source", false)
	b.play(t, s, "source", 0)
	b.observe(t, func(v chromeStats) bool { return v.Frames >= chromeMinFrames })
	link := newBrowserLink(t, s, true)
	var offer string
	b.eval(t, "relayOffer()", &offer)
	status, answer, loc := whipRequest(t, s.HTTPBaseURL()+whipURL+"uplink", offer)
	if status != 201 || loc == "" || !strings.Contains(answer, "transport-cc") || !strings.Contains(answer, "transport-wide-cc") {
		t.Fatal("未协商 TWCC", status)
	}
	answer = strings.ReplaceAll(answer, " 127.0.0.1 "+strconv.Itoa(s.Ports().RTCUDP)+" typ host", " 127.0.0.1 "+strconv.Itoa(link.port)+" typ host")
	b.eval(t, "upload.setRemoteDescription({type:'answer',sdp:"+strconv.Quote(answer)+"})", nil)
	codecOnline(t, s, "uplink", true)
	link.measure(t, b)
	argsDelete(t, loc)
	b.eval(t, "upload.close();pc.close()", nil)
	codecOnline(t, s, "uplink", false)
	whipDoc(c, "WHIP", []any{status, link.twcc.Load() > 0})
	stop()
}

// measure 对照同一发送端的拥塞前后估计，要求带宽下降后继续发送并收到反馈。
func (l *browserLink) measure(t *testing.T, b *rtcChrome) {
	var before, low, after browserUplink
	defer func() {
		t.Logf("WHIP 上行 TWCC=%d 中断=%d 限速丢包=%d 前=%+v 低点=%+v 恢复=%+v", l.twcc.Load(), l.burst.Load(), l.limited.Load(), before, low, after)
	}()
	shellWaitFor(t, "收到上行 TWCC", func() bool {
		b.eval(t, "uplinkStats()", &before)
		return before.Frames >= 30 && before.BPS > 0 && l.twcc.Load() > 0
	})
	initial := l.twcc.Load()
	low = before
	start := time.Now()
	l.start.Store(&start)
	shellWaitFor(t, "限速与恢复", func() bool {
		b.eval(t, "uplinkStats()", &after)
		if after.BPS > 0 && after.BPS < low.BPS {
			low = after
		}
		return time.Since(start) > browserBlackout+browserCongestion && l.twcc.Load() > initial && low.BPS < before.BPS && after.BPS > low.BPS && after.Frames > low.Frames+chromeMinFrames
	})
	if l.burst.Load() == 0 || l.limited.Load() == 0 || l.passed.Load() == 0 {
		t.Fatal("上行拥塞未生效")
	}
}
