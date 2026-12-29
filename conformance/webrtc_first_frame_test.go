package conformance

import (
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
)

const (
	// 观察一个完整 GOP，不能只收到缓存就结束。超过连续五个帧周期没有显示新画面算停顿。
	firstObserveMS = 4200
	firstGapMS     = 333
	// 首屏要在可用关键帧出现后一秒内显示，实际耗时另存日志供两端比较。
	firstDeadlineMS = 1000
)

// 首屏脚本与 #108 共用同一个浏览器和播放函数，只在视频轨道旁路采集画面。
//
//go:embed testdata/webrtc_first_frame.js
var firstScript string

type firstShown struct {
	ID, Count             int
	At, Display, Expected int64
	RTP                   uint32
}

type firstPacket struct {
	At  int64
	RTP uint32
}

type firstSample struct {
	Click, Answer, Decoded int64
	DecodeFrame            int
	DecodeRTP              uint32
	KeyPacket              int64
	Frames                 []firstShown
	Error                  string
	Stats                  chromeStats
	Packet                 *firstPacket
	Sent, PLI              []int64
}

// TestRTCBrowserFirstFrame 同一发布端先后接入三个播放器。无缓存对照各用一条没有收到过 IDR 的新流。
func TestRTCBrowserFirstFrame(t *testing.T) {
	chromePath(t)
	harness.RequireFFmpeg(t)
	movie := firstMovie(t)
	for _, mode := range []string{"Cache", "Cold"} {
		t.Run(mode, func(t *testing.T) {
			c := rtcCase(t, nil, hlsOverlay("rtc", "externIP", "127.0.0.1"), hlsOverlay("rtc", "tcpPort", "0"), hlsOverlay("protocol", "add_mute_audio", "0"), hlsOverlay("general", "wait_add_track_ms", "0"))
			if mode == "Cache" {
				watchFirstSeries(t, c, movie)
				return
			}
			for i, phase := range []string{"after", "middle", "before"} {
				t.Run(phase, func(t *testing.T) {
					b := firstChrome(t)
					src := startFirstSource(t, c.Server(), movie, "cold"+phase, true)
					src.measure(t, b, c, []int{3, 22, 39}[i], mode+"-"+phase)
				})
			}
		})
	}
}

// firstChrome 调整视口，以便并排保留首次提交的画面和直播图像。
func firstChrome(t *testing.T) *rtcChrome {
	t.Helper()
	b := openChrome(t)
	b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{"width": 708, "height": 405, "deviceScaleFactor": 2, "mobile": false})
	b.eval(t, firstScript, nil)
	return b
}

// watchFirstSeries 三次点击相隔至少两组，预留实际播放、断开与读者回收的时间。
func watchFirstSeries(t *testing.T, c *harness.Case, movie []probe.Packet) {
	t.Helper()
	b := firstChrome(t)
	src := startFirstSource(t, c.Server(), movie, "cache", false)
	for i, phase := range []string{"after", "middle", "before"} {
		join := []int{firstGOP + 3, 3*firstGOP + 22, 5*firstGOP + 39}[i]
		t.Run(phase, func(t *testing.T) {
			src.measure(t, b, c, join, "Cache-"+phase)
		})
	}
}

// measure 退出时确认读者回到零，重接时才不会沿用前一个播放器的会话和缓存。
func (src *firstSource) measure(t *testing.T, b *rtcChrome, c *harness.Case, join int, label string) {
	t.Helper()
	src.await(t, join)
	v := src.watch(t, b, c.Server())
	v.record(t, b, c.Server().Target().String()+"-"+label)
	b.eval(t, "closeFirst()", nil)
	shellWaitFor(t, "断开后零读者", func() bool {
		info := shellAPI(t, c.Server(), "getMediaInfo", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", src.name)
		return info["readerCount"] == float64(0) && info["totalReaderCount"] == float64(0)
	})
	src.picture(t, b, v.Frames[0].ID)
	v.check(t, join, c.Server().Target() == harness.TargetGo)
	whipDoc(c, label, []any{v.Stats.Codec, v.Stats.Width, v.Stats.Height, v.DecodeFrame, v.Frames[0].ID / firstGOP})
}

// watch 把线上每个 Marker 的到达时点与首个解码帧的 RTP 时间戳匹配，分开计算服务端等待和解码耗时。
// 仅有一路视频，动态负载类型可以排除 STUN、DTLS 和 RTCP。
func (src *firstSource) watch(t *testing.T, b *rtcChrome, s harness.Server) firstSample {
	t.Helper()
	var packet *firstPacket
	var mu sync.Mutex
	markers := make(map[uint32]int64)
	link := observedBrowserLink(t, s, false, func(buf []byte) {
		if len(buf) < 12 || buf[0]>>6 != 2 || buf[1]&127 < 96 {
			return
		}
		now, stamp := time.Now().UnixMilli(), binary.BigEndian.Uint32(buf[4:8])
		mu.Lock()
		defer mu.Unlock()
		if packet == nil {
			packet = &firstPacket{now, stamp}
		}
		if buf[1]&128 != 0 {
			markers[stamp] = now
		}
	})
	src.exchange(t, b, s, link.port)
	var v firstSample
	shellWaitFor(t, "首帧出现并跨过一个 GOP", func() bool {
		v = firstSample{}
		b.eval(t, "firstReport()", &v)
		return v.Error != "" || len(v.Frames) > 1 && v.Frames[len(v.Frames)-1].At-v.Frames[0].At >= firstObserveMS
	})
	mu.Lock()
	v.Packet, v.KeyPacket = packet, markers[v.DecodeRTP]
	mu.Unlock()
	src.mu.Lock()
	defer src.mu.Unlock()
	v.Sent = append(v.Sent, src.sent...)
	v.PLI = append(v.PLI, src.pli...)
	return v
}

// exchange 用原生 play 协商，再将唯一的回环候选指向本连接的收包观察器。
func (src *firstSource) exchange(t *testing.T, b *rtcChrome, s harness.Server, port int) {
	t.Helper()
	var offer string
	b.eval(t, "playFirst.click(); firstOffer()", &offer)
	answer, loc := argsExchange(t, s, rtcPath+"type=play&app=live&stream="+src.name, offer)
	old := fmt.Sprintf(" 127.0.0.1 %d typ host", s.Ports().RTCUDP)
	if loc != "" || !strings.Contains(answer, old) {
		t.Fatal("应答缺少预期回环候选")
	}
	answer = strings.ReplaceAll(answer, old, fmt.Sprintf(" 127.0.0.1 %d typ host", port))
	b.eval(t, "firstAnswer("+strconv.Quote(answer)+")", nil)
}

// record 保留动态样本和截图。绝对时点、帧间隔和随机 RTP 起点只在本次运行中比较。
func (v firstSample) record(t *testing.T, b *rtcChrome, label string) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("首屏原始样本 %s %s", label, raw)
	if v.Error != "" || v.Packet == nil || len(v.Frames) == 0 {
		b.capture(t, label)
		t.Fatal("未能核实解码和显示", v.Error)
	}
	first := v.Frames[0]
	header := fmt.Sprintf("%s     /     H264     /     320 × 240     /     15 fps", label)
	detail := fmt.Sprintf("Click +0 ms    SDP +%d ms    RTP +%d ms    Decode +%d ms\nFirst display +%d ms    Decoded %d    PLI %d\nFirst frame #%d                         Live playback", v.Answer-v.Click, v.Packet.At-v.Click, v.Decoded-v.Click, first.Display-v.Click, v.Stats.Frames, v.Stats.Pli, first.ID)
	b.eval(t, "document.querySelector('header').textContent="+strconv.Quote(header)+";document.querySelector('pre').textContent="+strconv.Quote(detail), nil)
	b.capture(t, label)
}

// check 以条码和真正发包时点判断画面来自缓存还是后续 IDR，接入窗口必须在协商前后都成立。
func (v firstSample) check(t *testing.T, join int, goTarget bool) {
	t.Helper()
	cache := join >= firstGOP
	key := join / firstGOP * firstGOP
	next := key + firstGOP
	if len(v.Sent) <= next || v.Click < v.Sent[join] || v.Click >= v.Sent[join+3] || v.Answer < v.Click || v.Answer >= v.Sent[next] {
		t.Fatal("未在约定帧间接入")
	}
	start := v.Sent[next]
	if cache {
		start = v.Click
	} else {
		key = next
	}
	first := v.Frames[0]
	if v.Packet.At < v.Click || v.KeyPacket < v.Packet.At || v.Decoded < v.KeyPacket || v.DecodeFrame != key || first.ID/firstGOP != key/firstGOP || first.Display < start || first.Display-start > firstDeadlineMS {
		t.Fatalf("首屏起点或时间异常，预期从第 %d 帧解码，实测解码 %d，显示 %d，距可用点 %d ms", key, v.DecodeFrame, first.ID, first.Display-start)
	}
	// 官方直通在下一幅入站时已经发完首个 IDR，不能再额外合批一整帧。
	if !cache && (v.KeyPacket < v.Sent[key] || v.KeyPacket >= v.Sent[key+2]) {
		t.Fatalf("首个 IDR 从输入到末包到达耗时 %d ms，已经跨过两帧", v.KeyPacket-v.Sent[key])
	}
	if cache && first.Display >= v.Sent[next] {
		t.Fatal("缓存命中却等到下个关键帧")
	}
	s := v.Stats
	if s.State != "connected" || s.Codec != "video/H264" || s.Width != 320 || s.Height != 240 || s.Keys < 2 || s.Lost != 0 || len(v.Frames) < chromeMinFrames {
		t.Fatal("未连续播放", s)
	}
	maxGap := v.continuity(t, next, !goTarget && cache)
	t.Logf("第 %d 帧接入，SDP %d，首包 %d，解码 %d (#%d)，显示 %d (#%d)，最长间隔 %d ms，浏览器 PLI %d", join, v.Answer-v.Click, v.Packet.At-v.Click, v.Decoded-v.Click, v.DecodeFrame, first.Display-v.Click, first.ID, maxGap, s.Pli)
}

// continuity 按合成顺序逐帧核对实际源帧号和相邻间隔，扫描成本与显示帧数成正比。
func (v firstSample) continuity(t *testing.T, next int, oracleCache bool) int64 {
	t.Helper()
	var maxGap int64
	for i, f := range v.Frames[1:] {
		prev := v.Frames[i]
		maxGap = max(maxGap, f.Display-prev.Display)
		// 官方回放长 GOP 时 Chrome 会主动请求关键帧并停到下个 IDR，见 #181 实测。
		// Go 从首帧就检查连续性。官方有缓存时只容许这一次跨越下个 IDR 的停顿。
		recovery := oracleCache && prev.ID < next && f.ID >= next && f.Display-v.Sent[next] <= firstGapMS
		if f.ID <= prev.ID || f.ID >= len(v.Sent) || f.Display < v.Sent[f.ID] || f.Display-prev.Display > firstGapMS && !recovery {
			t.Fatal("显示倒退、超前或停顿", prev, f)
		}
	}
	return maxGap
}
