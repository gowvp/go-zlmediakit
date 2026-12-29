package conformance

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/pion/rtp"
)

const (
	// 四秒包含四组关键帧，足够区分周期性大帧和持续降低发送速率。
	downlinkWindow = 4 * time.Second
	// 独立丢包阶段每十包丢一包，与按字节限流分开统计。
	downlinkLossEvery = 10
	// 预热两个关键帧周期，避免把接入时集中到达的历史包当成稳态速率。
	downlinkWarmupMS = 2000
	// 各轮使用同一流名，避免通过换流绕过上次会话的清理。
	downlinkName = "downlink"
)

// downlinkCounts 分开统计输入、原发、重传和限流后的出包，避免把网络丢包误读为服务降码率。
type downlinkCounts struct {
	Input, Media, RTX, Passed, Dropped                    int
	Packets, WithTWCC, Reports, TWCC, FirstNACK, FirstPLI int
}

// downlinkTrace 在同一时间轴上记录两条 UDP 路径，每个包只入账一次，两个转发协程共享阶段边界。
type downlinkTrace struct {
	mu       sync.Mutex
	log      *json.Encoder
	err      error
	start    time.Time
	phase    string
	counts   downlinkCounts
	ext, rtx byte
	limit    browserLink
}

// newDownlinkTrace 只保存 SRTP 和 SRTCP 原报文，排除握手及鉴权材料。结束时两个转发协程都已退出。
func newDownlinkTrace(t *testing.T, s harness.Server) *downlinkTrace {
	t.Helper()
	dir := filepath.Join(harness.ModuleRoot(t), "tmp", "rtc-browser")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.CreateTemp(dir, s.Target().String()+"-downlink-*.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	t.Log("UDP 原始诊断", f.Name())
	w := bufio.NewWriter(f)
	tr := &downlinkTrace{start: time.Now(), log: json.NewEncoder(w)}
	t.Cleanup(func() {
		if err := errors.Join(tr.err, w.Flush(), f.Close()); err != nil {
			t.Error(err)
		}
	})
	return tr
}

// change 在转发时钟上切换阶段并返回上一段的实测时长，截图和轮询的开销也计入窗口。
func (tr *downlinkTrace) change(phase string) (downlinkCounts, time.Duration) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	now := time.Now()
	old, elapsed := tr.counts, now.Sub(tr.start)
	tr.phase, tr.start, tr.counts = phase, now, downlinkCounts{}
	tr.limit.window = time.Time{}
	return old, elapsed
}

// relay 复用浏览器回环转发。每个包处理一次，原始日志大小与本轮实收字节数成正比。
func (tr *downlinkTrace) relay(t *testing.T, s harness.Server, input bool) int {
	link := &browserLink{uplink: input, filter: func(fromServer bool, p []byte) bool {
		if len(p) < 8 || p[0]>>6 != 2 {
			return false
		}
		tr.mu.Lock()
		defer tr.mu.Unlock()
		drop := tr.packet(input, fromServer, p)
		if tr.err == nil {
			tr.err = tr.log.Encode(struct {
				Phase                   string
				Micros                  int64
				Input, FromServer, Drop bool
				Datagram                []byte
			}{tr.phase, time.Since(tr.start).Microseconds(), input, fromServer, drop, p})
		}
		return drop
	}}
	return startBrowserLink(t, s, link).port
}

// report 只从明文首部识别 SRTCP 的首条反馈，不猜测加密的复合报文内容。
func (c *downlinkCounts) report(p []byte) {
	c.Reports++
	switch {
	case p[1] == 205 && p[0]&31 == 15:
		c.TWCC++
	case p[1] == 205 && p[0]&31 == 1:
		c.FirstNACK++
	case p[1] == 206 && p[0]&31 == 1:
		c.FirstPLI++
	}
}

// packet 将输入、原发和重传分开计量，网络故障只作用于 WHEP 媒体。
func (tr *downlinkTrace) packet(input, fromServer bool, p []byte) bool {
	c := &tr.counts
	if p[1] >= 192 && p[1] <= 223 {
		if !input && !fromServer {
			c.report(p)
		}
		return false
	}
	if input && !fromServer {
		c.Input += len(p)
	}
	if input || !fromServer {
		return false
	}
	var h rtp.Header
	if _, err := h.Unmarshal(p); err != nil {
		tr.err = errors.Join(tr.err, err)
		return false
	}
	if h.PayloadType == tr.rtx {
		c.RTX += len(p)
	} else {
		c.Media += len(p)
	}
	if tr.ext != 0 && len(h.GetExtension(tr.ext)) == 2 {
		c.WithTWCC++
	}
	c.Packets++
	if tr.phase == "limited" && tr.limit.overBudget(time.Now(), len(p)) || tr.phase == "loss" && c.Packets%downlinkLossEvery == 0 {
		c.Dropped += len(p)
		return true
	}
	c.Passed += len(p)
	return false
}

// downlinkCandidate 只改回环 UDP 端口，保留服务选择的编解码器、反馈和扩展编号。
func downlinkCandidate(s harness.Server, body string, port int) (string, error) {
	original := " 127.0.0.1 " + strconv.Itoa(s.Ports().RTCUDP) + " typ host"
	if !strings.Contains(body, original) {
		return "", errors.New("应答未公布回环 UDP 候选")
	}
	return strings.ReplaceAll(body, original, " 127.0.0.1 "+strconv.Itoa(port)+" typ host"), nil
}

// publish 让 FFmpeg 按固定的编码参数持续发送，不让播放端网络改变输入源。代理只改 WHIP 应答中的 UDP 端口。
func (tr *downlinkTrace) publish(t *testing.T, s harness.Server) func() {
	port := tr.relay(t, s, true)
	base, err := url.Parse(s.HTTPBaseURL())
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(base)
	proxy.ModifyResponse = func(r *http.Response) error {
		if r.StatusCode != http.StatusCreated {
			return nil
		}
		body, readErr := io.ReadAll(r.Body)
		if err := errors.Join(readErr, r.Body.Close()); err != nil {
			return err
		}
		answer, err := downlinkCandidate(s, string(body), port)
		if err != nil {
			return err
		}
		r.Body = io.NopCloser(strings.NewReader(answer))
		r.ContentLength = int64(len(answer))
		r.Header.Set("Content-Length", strconv.Itoa(len(answer)))
		return nil
	}
	server := httptest.NewServer(proxy)
	t.Cleanup(server.Close)
	return runBrowserFFmpeg(t, s, downlinkName, []string{"-v", "error", "-re", "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=15",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-c:v", "libx264", "-threads", "1", "-profile:v", "baseline",
		"-bf", "0", "-g", "15", "-pix_fmt", "yuv420p", "-preset", "ultrafast", "-b:v", "600k", "-minrate", "600k", "-maxrate", "600k",
		"-bufsize", "600k", "-x264-params", "nal-hrd=cbr", "-c:a", "libopus", "-ar", "48000", "-ac", "2", "-f", "whip", server.URL + whipURL + downlinkName})
}

// play 用浏览器的原始能力和去掉 TWCC 的子集分别协商，其他反馈和编解码偏好保持不变。
func (tr *downlinkTrace) play(t *testing.T, b *rtcChrome, s harness.Server, enabled bool) string {
	var offer string
	b.eval(t, fmt.Sprintf("offer(%q,false)", s.Target().String()+"   /   live/"+downlinkName), &offer)
	if !enabled {
		var keep []string
		for line := range strings.SplitSeq(offer, "\r\n") {
			if !strings.Contains(line, "transport-wide-cc") && !strings.HasSuffix(line, " transport-cc") {
				keep = append(keep, line)
			}
		}
		offer = strings.Join(keep, "\r\n")
	}
	status, answer, loc := whipRequest(t, s.HTTPBaseURL()+whepURL+downlinkName, offer)
	if status != 201 || loc == "" {
		t.Fatal("WHEP 协商失败", status)
	}
	tr.negotiate(t, answer, enabled)
	answer, err := downlinkCandidate(s, answer, tr.relay(t, s, false))
	if err != nil {
		t.Fatal(err)
	}
	b.eval(t, "pc.setRemoteDescription({type:'answer',sdp:"+strconv.Quote(answer)+"})", nil)
	return loc
}

// negotiate 从应答获取本次连接的实际扩展和重传编号，避免将普通 RTP 或其他扩展计入 TWCC。
func (tr *downlinkTrace) negotiate(t *testing.T, answer string, enabled bool) {
	video := false
	feedback := false
	for line := range strings.SplitSeq(answer, "\r\n") {
		if strings.HasPrefix(line, "m=") {
			video = strings.HasPrefix(line, "m=video ")
		}
		if !video {
			continue
		}
		switch {
		case strings.HasPrefix(line, "a=rtcp-fb:") && strings.HasSuffix(line, " transport-cc"):
			feedback = true
		case strings.HasPrefix(line, "a=extmap:") && strings.Contains(line, "transport-wide-cc"):
			if _, err := fmt.Sscanf(line, "a=extmap:%d", &tr.ext); err != nil {
				t.Fatal(err)
			}
		case strings.HasPrefix(line, "a=rtpmap:") && strings.HasSuffix(strings.ToLower(line), " rtx/90000"):
			if _, err := fmt.Sscanf(line, "a=rtpmap:%d", &tr.rtx); err != nil {
				t.Fatal(err)
			}
		default:
			continue
		}
		t.Log("WHEP", line)
	}
	t.Logf("TWCC offer=%t answer feedback=%t ext=%d RTX=%d", enabled, feedback, tr.ext, tr.rtx)
	if feedback != enabled || (tr.ext != 0) != enabled || tr.rtx == 0 {
		t.Fatal("视频反馈或 RTX 协商结果不符")
	}
}

// downlinkSample 记录浏览器播放端的实际累计值，接收端没有报告带宽估算时不补零。
type downlinkSample struct {
	chromeStats
	VideoBytes, AudioBytes, Freezes int
	FrozenSeconds                   float64
	Incoming                        json.RawMessage
}

// readDownlink 把浏览器的实际接收量和冻结时长与同一播放窗口关联。带宽估算缺失时保留 null。
func readDownlink(t *testing.T, b *rtcChrome) downlinkSample {
	var v downlinkSample
	b.eval(t, `(async()=>{
		const s=await stats(), reports=await pc.getStats()
		for (const r of reports.values()) {
			if (r.type==='transport') s.incoming=reports.get(r.selectedCandidatePairId)?.availableIncomingBitrate ?? null
			if (r.type!=='inbound-rtp') continue
			if (r.kind==='video') Object.assign(s,{videoBytes:r.bytesReceived,freezes:r.freezeCount,frozenSeconds:r.totalFreezesDuration})
			if (r.kind==='audio') s.audioBytes=r.bytesReceived
		}
		return s
	})()`, &v)
	return v
}

// check 核对故障窗口和字节守恒。固定源在官方版仍按源速率转发，单看限速后接收量会误判。
func (c downlinkCounts) check(t *testing.T, phase string) {
	t.Helper()
	if c.Input == 0 || c.Media == 0 || c.Passed == 0 || c.Passed+c.Dropped != c.Media+c.RTX {
		t.Fatal("输入或转发计数异常", c)
	}
	if (phase == "limited" || phase == "loss") != (c.Dropped > 0) {
		t.Fatal("网络故障未按阶段生效", c)
	}
	if phase == "limited" && (c.Input <= 2*c.Passed || c.Media <= 2*c.Passed || c.RTX == 0) {
		t.Fatal("固定源限速时未复现原发超出链路预算且有重传", c)
	}
}

// window 保持同一连接跨过完整观察窗口，恢复阶段只认网络放开后新增的关键帧、播放帧和有效音频。
func (tr *downlinkTrace) window(t *testing.T, b *rtcChrome, label, phase string) downlinkCounts {
	base := readDownlink(t, b)
	tr.change(phase)
	var v downlinkSample
	first, firstKey := 0, 0
	captured := false
	shellWaitFor(t, phase+" 播放窗口", func() bool {
		v = readDownlink(t, b)
		elapsed := v.MS - base.MS
		if first == 0 && v.Frames > base.Frames && v.Presented > base.Presented {
			first = elapsed
		}
		if firstKey == 0 && v.Keys > base.Keys {
			firstKey = elapsed
		}
		if !captured && elapsed >= int((downlinkWindow-time.Second).Milliseconds()) {
			b.eval(t, fmt.Sprintf("show().then(()=>document.querySelector('header').textContent=%q)", label+"   /   "+phase), nil)
			b.capture(t, label+"-"+phase)
			captured = true
		}
		if elapsed < int(downlinkWindow.Milliseconds()) {
			return false
		}
		if phase == "limited" || phase == "loss" {
			return true
		}
		return first > 0 && firstKey > 0 && v.Frames >= base.Frames+chromeMinFrames && v.Samples > base.Samples && v.Energy > base.Energy && v.Peak > 0
	})
	counts, elapsed := tr.change("transition")
	t.Logf("%s %s %dms %+v 收端视频=%d 音频=%d 帧=%d 呈现=%d 样点=%d NACK=%d PLI=%d 冻结=%d/%.3fs 首帧=%dms 新关键帧=%dms 估算=%s 最终=%+v",
		label, phase, elapsed.Milliseconds(), counts, v.VideoBytes-base.VideoBytes, v.AudioBytes-base.AudioBytes, v.Frames-base.Frames, v.Presented-base.Presented,
		v.Samples-base.Samples, v.Nack-base.Nack, v.Pli-base.Pli, v.Freezes-base.Freezes, v.FrozenSeconds-base.FrozenSeconds, first, firstKey, v.Incoming, v.chromeStats)
	counts.check(t, phase)
	if v.State != "connected" {
		t.Fatal("播放连接中断", v.State)
	}
	return counts
}

// TestRTCBrowserDownlink 对同一信号源分别启用和取消 TWCC，验证实际收发、故障恢复和同名重连。
// 每轮的网络包数、码率、冻结时长和反馈到达时点随调度变化，只将稳定的解码和删除结果写入金样。
func TestRTCBrowserDownlink(t *testing.T) {
	c := chromeCase(t, false)
	s := c.Server()
	b := openChrome(t)
	prev := ""
	for _, enabled := range []bool{true, false} {
		label := fmt.Sprintf("%s-WHEP-TWCC-%t", s.Target(), enabled)
		tr := newDownlinkTrace(t, s)
		stop := tr.publish(t, s)
		loc := tr.play(t, b, s, enabled)
		if loc == prev {
			t.Fatal("同名重连复用旧会话")
		}
		prev = loc
		b.observe(t, func(v chromeStats) bool {
			return v.MS-v.FirstFrame >= downlinkWarmupMS && v.Frames >= chromeMinFrames && v.Energy > 0 && v.Codec == "video/H264" && v.Audio == "audio/opus" && v.Rate == 48000
		})
		feedback := 0
		for _, phase := range []string{"normal", "limited", "loss", "recovery"} {
			counts := tr.window(t, b, label, phase)
			feedback += counts.TWCC
			if !enabled && (counts.WithTWCC != 0 || counts.TWCC != 0) {
				t.Fatal("未协商时仍收到 TWCC")
			}
		}
		if enabled && s.Target() == harness.TargetGo && feedback == 0 {
			t.Fatal("Go 版未收到已协商的 TWCC 反馈")
		}
		closeDownlink(t, c, b, loc, enabled)
		stop()
	}
}

// closeDownlink 核对稳定的最终解码状态，删除后必须先等读者清零，才能停推同名重连。
func closeDownlink(t *testing.T, c *harness.Case, b *rtcChrome, loc string, enabled bool) {
	s := c.Server()
	v := readDownlink(t, b)
	if v.Nack == 0 || v.Retransmitted == 0 || v.Width != 320 || v.Height != 240 || v.MS < browserHoldMS {
		t.Fatal("丢包恢复或观察时长不符", v)
	}
	status, body, next := whipRequest(t, loc, "")
	if status != 200 || next != "" {
		t.Fatal(status, body)
	}
	whipDoc(c, fmt.Sprintf("TWCC-%t", enabled), []any{status, body, v.State, v.Codec, v.Width, v.Height, v.Audio, v.Rate})
	b.eval(t, "pc.close()", nil)
	shellWaitFor(t, "读者清零", func() bool {
		info := shellAPI(t, s, "getMediaInfo", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", downlinkName)
		return info["readerCount"] == float64(0)
	})
}
