package conformance

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
)

const (
	// captureFrames 取一个关键帧起的连续片段，避免收尾时不同的缓存刷新时机。
	captureFrames = 5
	// capturePackets 限制等待第二个 GOP 的包数，异常流不能无限读。
	capturePackets = 96
)

// senderActive 让服务端回连真实接收端，用测试台变量隔离容器地址和临时端口。
func senderActive(t *testing.T, c *harness.Case, tcp, ps bool) net.Conn {
	req := senderAPI("startSendRtp", "ssrc", "12345", "is_udp", senderFlag(!tcp), "use_ps", senderFlag(ps))
	return senderConnect(t, c, tcp, req)
}

// senderConnect 统一分配收包端口，避免各封装各自绑定固定端口。
func senderConnect(t *testing.T, c *harness.Case, tcp bool, req harness.Request) net.Conn {
	req.Target += "&dst_url={{hook.hostname}}&dst_port={{sink}}"
	if !tcp {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() }) // 尽力清理：测试结束
		c.SetVar("sink", strconv.Itoa(conn.LocalAddr().(*net.UDPAddr).Port))
		senderStart(t, c, req)
		return conn
	}
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close() // 尽力清理：测试结束
	c.SetVar("sink", strconv.Itoa(ln.Addr().(*net.TCPAddr).Port))
	senderStart(t, c, req)
	if err := ln.SetDeadline(time.Now().Add(senderWait)); err != nil {
		t.Fatal(err)
	}
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() }) // 尽力清理：测试结束
	return conn
}

// senderFlag 使用 HTTP 参数的 0 和 1，保留真实请求的协议开关。
func senderFlag(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// senderPassive 连接由服务分配的真实监听端口，UDP 需要先发打洞包。
func senderPassive(t *testing.T, c *harness.Case, tcp, ps bool) net.Conn {
	port := senderStart(t, c, senderAPI("startSendRtpPassive", "ssrc", "12345", "is_udp", senderFlag(!tcp), "use_ps", senderFlag(ps)))
	conn := senderDial(t, port, tcp)
	if !tcp {
		if _, err := conn.Write([]byte("hello")); err != nil {
			t.Fatal(err)
		}
	}
	return conn
}

// TestRTPSenderMedia 对同一份 PS/H264 输入，逐格核对主动、被动两种传输和两种封装。
func TestRTPSenderMedia(t *testing.T) {
	for _, mode := range []string{"Active", "Passive"} {
		for _, network := range []string{"TCP", "UDP"} {
			for _, format := range []string{"PS", "ES"} {
				t.Run(mode+network+format, func(t *testing.T) {
					t.Parallel()
					c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "收取 PS/H264 并转发到本机测试端口"})
					pkts := senderVideo(t)
					src := senderSource(t, c, "sender", pkts[:senderPrime], false)
					tcp, ps := network == "TCP", format == "PS"
					open := senderActive
					if mode == "Passive" {
						open = senderPassive
					}
					conn := open(t, c, tcp, ps)
					rtpHTTP(c, senderAPI("listRtpSender"))
					senderFeed(t, src, pkts[senderPrime:])
					c.Doc("H264", func(harness.Server) (any, error) { return captureSender(t, conn, tcp, ps), nil })
					rtpHTTP(c, senderAPI("stopSendRtp", "ssrc", "12345"))
					rtpHTTP(c, senderAPI("stopSendRtp", "ssrc", "12345"))
					rtpHTTP(c, senderAPI("listRtpSender"))
				})
			}
		}
	}
}

// captureSender 解出 H264 片段，起始序号与绝对时间依赖订阅时机，逐包检查连续性与帧间时钟。
// 允许超长：同一次采集既要关联 RTP 分片和时间戳，又要保留解码器状态，放在同一循环里。
func captureSender(t *testing.T, conn net.Conn, tcp, ps bool) any {
	var elementary bytes.Buffer
	var prev *rtp.Packet
	var marks int
	demux := mpegps.NewDemuxer(func(p mpegps.Packet) {
		if p.CodecID == mpegps.StreamH264 {
			elementary.Write(p.Data)
		}
	}, nil)
	decoder := rtp.NewH264Decoder()
	for i := range capturePackets {
		data := senderRead(t, conn, tcp, 96)
		pkt := &rtp.Packet{Data: append(make([]byte, 4), data...)}
		if prev != nil {
			delta := pkt.Stamp() - prev.Stamp()
			if pkt.Seq() != prev.Seq()+1 || delta != 0 && (delta < 5850 || delta > 6120) {
				t.Fatalf("包 %d 序号 %d → %d，时间戳增量 %d", i, prev.Seq(), pkt.Seq(), delta)
			}
		}
		prev = pkt
		if pkt.Mark() {
			marks++
		}
		if ps {
			if i == 0 && !bytes.HasPrefix(pkt.Payload(), []byte{0, 0, 1, 0xba}) {
				t.Fatalf("PS 首包缺少 pack header: %x", pkt.Payload()[:min(12, len(pkt.Payload()))])
			}
			if _, err := demux.Input(pkt.Payload()); err != nil {
				t.Fatal(err)
			}
		} else {
			frames, gop := decoder.Input(pkt)
			if gop {
				t.Logf("收到 GOP 起始包 %d", pkt.Seq())
			}
			for _, f := range frames {
				elementary.Write(f.Data)
			}
		}
		if marks > 0 && bytes.Contains(elementary.Bytes(), []byte{0, 0, 1, 0x65}) {
			units := rtptest.H264AccessUnits(elementary.Bytes())
			for j, u := range units {
				if bytes.Contains(u, []byte{0, 0, 1, 0x65}) && len(units)-j >= captureFrames {
					return senderProbe(t, bytes.Join(units[j:j+captureFrames], nil))
				}
			}
		}
	}
	t.Fatal("未收齐关键帧后的连续视频片段")
	return nil
}

// senderProbe 用独立解码器确认每个视频帧的宽高、帧类型和关键帧标记，避免只比包头。
func senderProbe(t *testing.T, data []byte) string {
	cmd := exec.Command("ffprobe", "-v", "error", "-f", "h264", "-i", "pipe:0", "-show_entries", "frame=key_frame,width,height,pict_type", "-of", "csv=p=0")
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.CombinedOutput()
	if err != nil || bytes.Count(out, []byte("320,240")) != captureFrames {
		t.Fatalf("ffprobe: %v %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestRTPSenderTalk 用两路不同的收流连接验证音频沿目标连接返回；停止后还能重新开始。
func TestRTPSenderTalk(t *testing.T) {
	for _, network := range []string{"UDP", "TCP"} {
		t.Run(network, func(t *testing.T) {
			t.Parallel()
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "建立两路 RTP 收流并通过目标连接反向发送 PCMA"})
			tcp := network == "TCP"
			pkts, err := rtptest.PSRTP(nil, rtptest.Options{SSRC: 88, Audio: &rtptest.Audio{Stream: mpegps.StreamG711A, FrameBytes: 160, Fill: 0x59, IntervalMs: 20, Count: 100}})
			if err != nil {
				t.Fatal(err)
			}
			src := senderSource(t, c, "voice", pkts[:20], false)
			target := senderSource(t, c, "target", rtpPackets(t, 89)[:senderPrime], tcp)
			for i := range 2 {
				port := senderStart(t, c, harness.API("startSendRtpTalk", "vhost", "__defaultVhost__", "app", "rtp", "stream", "voice", "recv_stream_id", "target", "ssrc", strconv.Itoa(12345+i), "type", "0", "pt", "8", "only_audio", "1"))
				if strconv.Itoa(port) != strings.Split(target.RemoteAddr().String(), ":")[1] {
					t.Fatal("对讲未复用目标端口")
				}
				rtpSend(t, src, pkts[20+i*40:60+i*40], false)
				first := senderVoice(t, target, tcp, uint32(12345+i))
				second := senderVoice(t, target, tcp, uint32(12345+i))
				if binary.BigEndian.Uint16(second[2:]) != binary.BigEndian.Uint16(first[2:])+1 || !bytes.Equal(first[12:], bytes.Repeat([]byte{0x59}, len(first)-12)) {
					t.Fatalf("对讲序号或采样内容异常 %x %x", first[:12], second[:12])
				}
				c.Doc(fmt.Sprintf("PCMA%d", i), func(harness.Server) (any, error) {
					return []uint32{uint32(len(first) - 12), binary.BigEndian.Uint32(second[4:]) - binary.BigEndian.Uint32(first[4:])}, nil
				})
				rtpHTTP(c, harness.API("stopSendRtp", "vhost", "__defaultVhost__", "app", "rtp", "stream", "voice"))
			}
		})
	}
}

// senderVideo 连续封装两个 GOP，让被动连接接通后还能收到下一个完整关键帧。
func senderVideo(t *testing.T) [][]byte {
	data, err := os.ReadFile(filepath.Join("..", "testdata", "media", "h264_320x240_15.h264"))
	if err != nil {
		t.Fatal(err)
	}
	units := rtptest.H264AccessUnits(data)
	pkts, err := rtptest.PSRTP(append(units, units...), rtptest.Options{SSRC: 1, FPS: 15})
	if err != nil {
		t.Fatal(err)
	}
	return pkts
}

// senderFeed 按包限速推送，避免容器端口转发时突发 UDP 流量挤满内核队列。
func senderFeed(t *testing.T, src net.Conn, pkts [][]byte) {
	tick := time.NewTicker(3 * time.Millisecond)
	defer tick.Stop()
	for _, p := range pkts {
		<-tick.C
		if _, err := src.Write(p); err != nil {
			t.Fatal(err)
		}
	}
}

// TestRTPSenderTS 检查 type=2 发出的每片都是完整 TS 包，并交给 ffprobe 识别视频轨道。
func TestRTPSenderTS(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "通过主动 TCP 发送 TS"})
	pkts := senderVideo(t)
	src := senderSource(t, c, "sender", pkts[:senderPrime], false)
	conn := senderConnect(t, c, true, senderAPI("startSendRtp", "ssrc", "12345", "type", "2", "is_udp", "0"))
	senderFeed(t, src, pkts[senderPrime:])
	var data bytes.Buffer
	for range 35 {
		p := senderRead(t, conn, true, 33)[12:]
		if len(p)%188 != 0 {
			t.Fatalf("TS 分片未对齐：%d", len(p))
		}
		for off := 0; off < len(p); off += 188 {
			if p[off] != 0x47 {
				t.Fatalf("TS 同步字节错误：%x", p[off])
			}
		}
		data.Write(p)
	}
	c.Doc("TS", func(harness.Server) (any, error) {
		cmd := exec.Command("ffprobe", "-v", "quiet", "-f", "mpegts", "-i", "pipe:0", "-select_streams", "v:0", "-show_entries", "stream=codec_name,width,height", "-of", "csv=p=0")
		cmd.Stdin = &data
		out, err := cmd.Output()
		if err != nil || !bytes.Contains(out, []byte("h264,320,240")) {
			return nil, fmt.Errorf("ffprobe 未识别 TS 轨道：%v %s", err, out)
		}
		return strings.TrimSpace(string(out)), nil
	})
}

// senderVoice 复用连接时只接受本轮 SSRC；上轮只送了 40 个 20ms 音频帧，最多可能残留 8 包。
func senderVoice(t *testing.T, conn net.Conn, tcp bool, id uint32) []byte {
	for range 9 {
		p := senderPacket(t, conn, tcp, 8)
		if got := binary.BigEndian.Uint32(p[8:]); got == id {
			return p
		} else if got != 12345 || id != 12346 {
			t.Fatalf("异常的对讲 SSRC：%d", got)
		}
	}
	t.Fatal("没有收到新一轮对讲的数据")
	return nil
}
