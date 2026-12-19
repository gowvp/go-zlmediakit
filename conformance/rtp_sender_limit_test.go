package conformance

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
)

const (
	// limitFrames 用 700 帧 PCMA 填满 TCP 发送缓冲区，含 PS 和 RTP 头的输入不超过 31 MiB。
	limitFrames = 700
	limitBytes  = 31 << 20
	// limitWait 分别限制源写入和收流进度观察窗口，目标恢复读取后再次等待收完。
	limitWait = 3 * time.Second
	// limitPrime 建立源时先发送四帧多的 RTP 分片，确认发布后启动外发。
	limitPrime = 80
)

// TestRTPSenderLimit 对照 TCP 目标慢读前后的源帧数，避免把 Docker 或内核缓冲区当成服务端进度。
func TestRTPSenderLimit(t *testing.T) {
	for _, flag := range []string{"default", "0", "1"} {
		t.Run(flag, func(t *testing.T) {
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "核实 TCP 目标慢读时是否限制源收流"})
			src, data := limitedAudio(t, c)
			req := voiceAPI("startSendRtp", "ssrc", "12345", "is_udp", "0", "use_ps", "1", "only_audio", "1")
			if flag != "default" {
				req.Target += "&enable_origin_recv_limit=" + flag
			}
			dst := senderConnect(t, c, true, req)
			if err := dst.(*net.TCPConn).SetReadBuffer(32 << 10); err != nil {
				t.Fatal(err)
			}
			paused, complete := checkSlowTCP(t, c, src, dst, data)
			if paused != (flag == "1") {
				t.Fatalf("慢读限速开关 %s，实际是否停滞 %v", flag, paused)
			}
			// 暂停时已经缓存的帧数由两侧 TCP 缓冲区决定，仅记录是否停滞和排空后的精确帧数。
			c.Doc("origin", func(harness.Server) (any, error) {
				return map[string]any{"paused": paused, "complete": complete}, nil
			})
		})
	}
}

// limitedAudio 将每个 RTP 包加上 TCP 长度前缀，合成一次有明确上限的写入，避免几万次系统调用。
func limitedAudio(t *testing.T, c *harness.Case) (net.Conn, []byte) {
	pkts, err := rtptest.PSRTP(nil, rtptest.Options{SSRC: 88, Audio: &rtptest.Audio{Stream: mpegps.StreamG711A, FrameBytes: 44 << 10, Fill: 0x59, IntervalMs: 20, Count: limitFrames}})
	if err != nil {
		t.Fatal(err)
	}
	src := senderSource(t, c, "voice", pkts[:limitPrime], true)
	var data bytes.Buffer
	for _, p := range pkts[limitPrime:] {
		data.Write(rtptest.TCPFrame(p))
	}
	if data.Len() > limitBytes {
		t.Fatal("超过测试流量上限")
	}
	return src, data.Bytes()
}

// checkSlowTCP 推流写入允许暂时超时，目标恢复读取后要补写剩余字节并收齐全部帧。
func checkSlowTCP(t *testing.T, c *harness.Case, src, dst net.Conn, data []byte) (bool, int) {
	if err := src.SetWriteDeadline(time.Now().Add(limitWait)); err != nil {
		t.Fatal(err)
	}
	n, err := pacedVoice(src, data)
	if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal(err)
	}
	before := waitOriginFrames(t, c)
	if before < limitFrames {
		senderSource(t, c, "other", rtpPackets(t, 89)[:senderPrime], true)
		rtpHTTP(c, harness.API("closeRtpServer", "stream_id", "other"))
	}
	if err := dst.SetReadDeadline(time.Now().Add(3 * limitWait)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, e := io.Copy(io.Discard, dst); done <- e }()
	if err := src.SetWriteDeadline(time.Now().Add(limitWait)); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Write(data[n:]); err != nil {
		t.Fatal(err)
	}
	after := waitOriginFrames(t, c)
	t.Logf("慢读时已写 %d/%d，源帧数 %d，恢复后 %d", n, len(data), before, after)
	if before <= 0 || after != limitFrames {
		t.Fatal("源没有正常推进或恢复")
	}
	rtpHTTP(c, voiceAPI("stopSendRtp"))
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil && !errors.Is(err, net.ErrClosed) {
		t.Fatal(err)
	}
	return before < limitFrames, after
}

// waitOriginFrames 以真实源帧数判断进度，只有收齐或到达观察窗口才结束。
func waitOriginFrames(t *testing.T, c *harness.Case) int {
	deadline := time.Now().Add(limitWait)
	for {
		info := rtpQuery(t, c, "getMediaInfo", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "rtp", "stream", "voice")
		tracks, ok := info["tracks"].([]any)
		if !ok || len(tracks) == 0 {
			t.Fatalf("未取得轨道 %v", info)
		}
		track, ok := tracks[0].(map[string]any)
		if !ok {
			t.Fatal("轨道格式错误")
		}
		n, ok := track["frames"].(float64)
		if !ok {
			t.Fatal("帧数格式错误")
		}
		if n >= limitFrames || time.Now().After(deadline) {
			return int(n)
		}
		<-time.After(rtpPollInterval)
	}
}

// pacedVoice 按 256 KiB 一批发送，让收流和外发的事件循环交替执行，防止所有数据在首次写满目标前已经进入缓存。
func pacedVoice(src net.Conn, data []byte) (int, error) {
	const batch = 256 << 10
	pacer := time.NewTicker(8 * time.Millisecond)
	defer pacer.Stop()
	sent := 0
	for sent < len(data) {
		<-pacer.C
		n, err := src.Write(data[sent:min(sent+batch, len(data))])
		sent += n
		if err != nil {
			return sent, err
		}
	}
	return sent, nil
}
