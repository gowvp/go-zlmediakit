package conformance

import (
	"bytes"
	"encoding/binary"
	"net"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
)

const (
	// 以每包 100 毫秒接收 33 秒，跨过默认 30 秒保活窗口。每包由五帧 20 毫秒的 PCMA 组成。
	sustainedPackets = 330
	sustainedBatch   = 5
	sustainedBytes   = 800
	// 发布和开始外发之间可能有少量缓存，预先送两包，防止等下一包刷新时双方互等。
	sustainedPrime = 20
	sustainedLead  = 2 * sustainedBatch
)

type sustainedSink struct {
	conn    net.Conn
	tcp     bool
	id      uint32
	seq     uint16
	stamp   uint32
	samples []byte
}

// TestRTPSenderSustained 在同一音频源上同时订阅 TCP 和 UDP，验证持续发送、并发停发及同名重新接入。
func TestRTPSenderSustained(t *testing.T) {
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "启动低码率双路外发，停发后重新接入"})
	count := sustainedPrime + 2*sustainedLead + (sustainedPackets+2)*sustainedBatch
	pkts, err := rtptest.PSRTP(nil, rtptest.Options{SSRC: 88, Audio: &rtptest.Audio{
		Stream: mpegps.StreamG711A, FrameBytes: 160, Fill: 0x59, IntervalMs: 20, Count: count,
	}})
	if err != nil {
		t.Fatal(err)
	}
	src := senderSource(t, c, "voice", pkts[:sustainedPrime], true)
	pkts = pkts[sustainedPrime:]
	for _, n := range []int{sustainedPackets, 2} {
		sinks := []sustainedSink{{tcp: true, id: 201}, {id: 202}}
		for i, s := range sinks {
			req := voiceAPI("startSendRtp", "ssrc", strconv.Itoa(int(s.id)), "type", "0", "pt", "8", "only_audio", "1", "is_udp", senderFlag(!s.tcp))
			sinks[i].conn = senderConnect(t, c, s.tcp, req)
		}
		size := sustainedLead + n*sustainedBatch
		sustainedTransfer(t, src, pkts[:size], sinks)
		pkts = pkts[size:]
		sustainedStop(t, c, sinks)
		for _, s := range sinks {
			s.decode(t)
		}
	}
	rtpHTTP(c, harness.API("closeRtpServer", "stream_id", "voice"))
	rtpWaitInfo(t, c, "voice", false)
}

// sustainedTransfer 按源时钟推送两路共约 520 KiB 的样本，逐包读取，避免只验证开始和结束时的状态。
func sustainedTransfer(t *testing.T, src net.Conn, pkts [][]byte, sinks []sustainedSink) {
	rtpSend(t, src, pkts[:sustainedLead], true)
	start := time.Now()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for i := sustainedLead; i < len(pkts); i += sustainedBatch {
		<-tick.C
		rtpSend(t, src, pkts[i:i+sustainedBatch], true)
		for j := range sinks {
			sinks[j].read(t)
		}
	}
	t.Logf("双路实收各 %d 包，耗时 %s", len(sinks[0].samples)/sustainedBytes, time.Since(start))
}

// read 校验每个包属于当前订阅，首包后的序号和采样时钟都必须连续。
func (s *sustainedSink) read(t *testing.T) {
	t.Helper()
	p := senderPacket(t, s.conn, s.tcp, 8)
	seq, stamp := binary.BigEndian.Uint16(p[2:]), binary.BigEndian.Uint32(p[4:])
	if binary.BigEndian.Uint32(p[8:]) != s.id || !bytes.Equal(p[12:], bytes.Repeat([]byte{0x59}, sustainedBytes)) {
		t.Fatalf("SSRC %d 收到异常包，头 %x，载荷长 %d", s.id, p[:12], len(p)-12)
	}
	if len(s.samples) > 0 && (seq != s.seq+1 || stamp-s.stamp != sustainedBytes) {
		t.Fatalf("SSRC %d 序号 %d → %d，时间戳 %d → %d", s.id, s.seq, seq, s.stamp, stamp)
	}
	s.samples = append(s.samples, p[12:]...)
	s.seq, s.stamp = seq, stamp
}

// decode 让独立解码器读完每路实收音频，核对单声道 8 kHz 的 16 位输出样本数。
func (s *sustainedSink) decode(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-xerror", "-f", "alaw", "-ar", "8000", "-ac", "1", "-i", "pipe:0", "-f", "s16le", "pipe:1")
	cmd.Stdin = bytes.NewReader(s.samples)
	out, err := cmd.Output()
	if err != nil || len(out) != 2*len(s.samples) {
		t.Fatalf("SSRC %d 解码 %v，%d 个样本得到 %d 字节", s.id, err, len(s.samples), len(out))
	}
	t.Logf("SSRC %d 解码 %d 个 8 kHz 单声道采样", s.id, len(out)/2)
}

// sustainedStop 并发停止两个 SSRC，等两条独立响应都返回再对照空列表，避免操作顺序写进金样。
func sustainedStop(t *testing.T, c *harness.Case, sinks []sustainedSink) {
	results := make(chan error, len(sinks))
	for _, s := range sinks {
		req := voiceAPI("stopSendRtp", "ssrc", strconv.Itoa(int(s.id)))
		go func() { results <- senderStop(c.Server(), req) }()
	}
	for range sinks {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	rtpHTTP(c, voiceAPI("listRtpSender"))
}
