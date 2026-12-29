//go:build zlmsoak

package conformance

import (
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// 两个负载独立启停，避免把先后建立的会话相加。每轮共观察 16 秒，超过默认握手超时。
	viewerWindow  = 4 * time.Second
	viewerSamples = 4
	// 浏览器为每位观众分别创建传输、解码器和播放元素。建连和逐路取样的开销都是 O(观众数)。
	viewerScript = `
 const viewers = []
 async function viewerOffer() {
   const pc = new RTCPeerConnection()
   const el = document.createElement('video')
   el.autoplay = true
   el.muted = true
   pc.ontrack = event => { el.srcObject = new MediaStream([event.track]) }
   pc.addTransceiver('video', {direction:'recvonly'})
   viewers.push({pc,el})
   await pc.setLocalDescription(await pc.createOffer())
   return pc.localDescription.sdp
 }
 async function viewerStats({pc,el}) {
   const report = await pc.getStats()
   const r = [...report.values()].find(x => x.type === 'inbound-rtp' && x.kind === 'video')
   const transport = report.get(r?.transportId)
   const pair = report.get(transport?.selectedCandidatePairId)
   const remote = report.get(pair?.remoteCandidateId)
   return {state:pc.connectionState,codec:report.get(r?.codecId)?.mimeType,
           width:el.videoWidth,height:el.videoHeight,frames:r?.framesDecoded,keys:r?.keyFramesDecoded,
           presented:el.getVideoPlaybackQuality().totalVideoFrames,port:remote?.port,protocol:remote?.protocol,
           nack:r?.nackCount,lost:r?.packetsLost}
 }
 `
)

// viewerSample 保留浏览器实际选中的候选端口，和逐连接抓包入口核对。
type viewerSample struct {
	chromeStats
	Port     int
	Protocol string
}

// viewerWire 每路只观察服务发出的 SRTP 包头，计数交给采样协程，包序号只在转发协程访问。
type viewerWire struct {
	port             int
	rtx              map[byte]bool
	seen             map[uint64]bool
	packets, repeats atomic.Int64
}

// count 按协商的 RTX 载荷和同 SSRC 重复序号计数。单次 16 秒窗口内远少于 65536 包，不跨完整序号周期。
func (w *viewerWire) count(b []byte) {
	if len(b) < 12 || b[0]>>6 != 2 || b[1] >= 192 && b[1] <= 223 {
		return
	}
	key := uint64(binary.BigEndian.Uint32(b[8:]))<<16 | uint64(binary.BigEndian.Uint16(b[2:]))
	if w.rtx[b[1]&127] || w.seen[key] {
		w.repeats.Add(1)
	}
	w.seen[key] = true
	w.packets.Add(1)
}

// viewerRelay 只将浏览器的目标端口改成独立回环探针；所有探针都把报文交给同一服务 UDP 端口。
func viewerRelay(t *testing.T, s harness.Server, answer string) (*viewerWire, string) {
	t.Helper()
	w := &viewerWire{rtx: map[byte]bool{}, seen: map[uint64]bool{}}
	for line := range strings.SplitSeq(answer, "\r\n") {
		if !strings.HasPrefix(line, "a=rtpmap:") {
			continue
		}
		var pt byte
		var codec string
		if n, err := fmt.Sscanf(line, "a=rtpmap:%d %s", &pt, &codec); err != nil || n != 2 {
			t.Fatal("无效编码表", line, err)
		}
		w.rtx[pt] = strings.EqualFold(codec, "rtx/90000")
	}
	w.port = observedBrowserLink(t, s, false, w.count).port
	orig := " 127.0.0.1 " + strconv.Itoa(s.Ports().RTCUDP) + " typ host"
	if !strings.Contains(answer, orig) {
		t.Fatal("服务没有公布统一 UDP 端口")
	}
	return w, strings.ReplaceAll(answer, orig, " 127.0.0.1 "+strconv.Itoa(w.port)+" typ host")
}

// TestWebRTCViewers 只对隔离的 Go 服务采样，每批保留全部播放连接并核验每位观众的连续解码。
func TestWebRTCViewers(t *testing.T) {
	target, err := harness.TargetFromEnv()
	if err != nil || target != harness.TargetGo {
		t.Fatal("容量采样仅适用于本机 Go 服务", target, err)
	}
	for _, n := range []int{30, 50} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			b := openChrome(t)
			s := harness.StartServer(t, harness.StartOptions{Threads: 4, ExtraOverlays: []harness.ConfigOverlay{
				hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("rtc", "tcpPort", "0"), hlsOverlay("protocol", "continue_push_ms", "0"),
			}})
			stop := browserPublish(t, s, "camera", false)
			pid, path := harness.MixedProcess(s)
			mixedBuild(t, path)
			b.eval(t, viewerScript, nil)
			// 逐路请求应答，保持已经建好的连接，全部开始播放后才计入采样。
			links := make([]*viewerWire, n)
			for i := range n {
				var offer string
				b.eval(t, "viewerOffer()", &offer)
				answer := regressionAnswer(t, s, regressionPlay, offer)
				links[i], answer = viewerRelay(t, s, answer)
				b.eval(t, fmt.Sprintf("viewers[%d].pc.setRemoteDescription({type:'answer',sdp:%q})", i, answer), nil)
			}
			viewersObserve(t, b, s, pid, links)
			b.eval(t, "viewers.forEach(({pc,el})=>{pc.close();el.srcObject=null})", nil)
			shellWaitFor(t, "全部观众退出", func() bool { return viewerCount(t, s) == 0 })
			stop()
		})
	}
}

// viewerCount 从独立服务的媒体表核对订阅数，避免客户端重复统计同一会话。
func viewerCount(t *testing.T, s harness.Server) int {
	t.Helper()
	info := shellAPI(t, s, "getMediaInfo", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", "camera")
	n, ok := info["readerCount"].(float64)
	if !ok {
		t.Fatal("缺少读者计数", info)
	}
	return int(n)
}

// viewersObserve 连续多次检查每个接收端，按服务 PID 读取 CPU 和常驻内存，重传按接收端累计计数。
func viewersObserve(t *testing.T, b *rtcChrome, s harness.Server, pid string, links []*viewerWire) {
	n := len(links)
	t.Helper()
	var prev []viewerSample
	shellWaitFor(t, "全部观众实际解码", func() bool {
		b.eval(t, "Promise.all(viewers.map(viewerStats))", &prev)
		for _, v := range prev {
			if v.Frames < chromeMinFrames || v.Presented < 1 {
				return false
			}
		}
		return len(prev) == n && viewerCount(t, s) == n
	})
	tick := time.NewTicker(viewerWindow)
	defer tick.Stop()
	for sample := range viewerSamples {
		<-tick.C
		var current []viewerSample
		b.eval(t, "Promise.all(viewers.map(viewerStats))", &current)
		if len(current) != n || viewerCount(t, s) != n {
			t.Fatal("观众数变化", len(current), viewerCount(t, s))
		}
		viewerProgress(t, prev, current, links)
		var cpu float64
		var rss int
		out := mixedCommand(t, "ps", "-p", pid, "-o", "%cpu=,rss=")
		if k, err := fmt.Sscan(out, &cpu, &rss); err != nil || k != 2 || rss <= 0 || cpu < 0 {
			t.Fatalf("服务进程采样失败 %q %v", out, err)
		}
		t.Logf("观众=%d 样本=%d UDP=%d CPU=%.1f%% RSS=%d KiB", n, sample+1, s.Ports().RTCUDP, cpu, rss)
		prev = current
	}
}

// viewerProgress 逐路核对候选、H264 解码与显示进度，防止总帧数掩盖个别断流。
func viewerProgress(t *testing.T, prev, current []viewerSample, links []*viewerWire) {
	t.Helper()
	low, high, lost, nacks, retrans := current[0].Frames, current[0].Frames, 0, 0, 0
	for i, v := range current {
		if v.State != "connected" || v.Protocol != "udp" || v.Port != links[i].port || v.Codec != "video/H264" || v.Width != 320 || v.Height != 240 || v.Keys < 1 ||
			links[i].packets.Load() == 0 || v.Frames <= prev[i].Frames || v.Presented <= prev[i].Presented {
			t.Fatalf("第 %d 路解码、协议或重传统计异常 %+v，前次 %+v", i+1, v, prev[i])
		}
		low, high = min(low, v.Frames), max(high, v.Frames)
		lost += v.Lost
		nacks += v.Nack
		retrans += int(links[i].repeats.Load())
	}
	t.Logf("各路累计解码帧区间 %d–%d，累计丢包 %d，NACK %d，收到重传包 %d", low, high, lost, nacks, retrans)
}

// TestWebRTCViewerCounter 排除控制包和跨 SSRC 同序号误计，并用两个真实 RTP 格式的重传包验证计数器不是常量零。
func TestWebRTCViewerCounter(t *testing.T) {
	w := viewerWire{rtx: map[byte]bool{103: true}, seen: map[uint64]bool{}}
	w.count(nil)
	w.count([]byte{0x80, 205, 0, 2, 0, 0, 0, 1, 0, 0, 0, 1})
	if w.packets.Load() != 0 || w.repeats.Load() != 0 {
		t.Fatal("错误计入截短包或 RTCP")
	}
	for _, ssrc := range []uint32{1, 2, 1} {
		w.count(proxyDirectPacketBytes(102, ssrc, 9000, 42, true, []byte{0x65}))
	}
	w.count(proxyDirectPacketBytes(103, 3, 9000, 7, false, []byte{0, 42, 0x65}))
	if w.packets.Load() != 4 || w.repeats.Load() != 2 {
		t.Fatal("重传统计不符", w.packets.Load(), w.repeats.Load())
	}
}
