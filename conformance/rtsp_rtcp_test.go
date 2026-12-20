package conformance

import (
	"encoding/binary"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

const (
	// 固定 PCMA 的源标识与发送时间，便于逐位核对 RR 的 LSR 和包计数。
	reportSSRC = 0x12345678
	reportNTP  = 0xe923456780000000
	reportSDP  = "v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=rtcp\r\nt=0 0\r\nm=audio 0 RTP/AVP 8\r\na=rtpmap:8 PCMA/8000\r\na=control:trackID=0\r\n"
	// 本机请求和媒体包设置独立的上限，避免对端无响应时一直等。
	reportWait = 2 * time.Second
	// 官方每五秒定期回复，给本地转发多留一个请求时限。
	reportIntervalWait = 5*time.Second + reportWait
)

// reportPeer 共用控制请求和读写断言，只有传输通道随 SETUP 改变。
type reportPeer struct {
	t       *testing.T
	c       *rtspwire.Client
	url, id string
	seq     int
	udp     [2]*net.UDPConn
	port    int
}

// openReportPeer 以单轨音频推拉，检查服务端是否按音频轨道实际使用 2、3 通道。
func openReportPeer(t *testing.T, addr, mode string, publish bool) *reportPeer {
	c, err := rtspwire.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	p := &reportPeer{t: t, c: c, url: "rtsp://" + addr + "/live/report138"}
	t.Cleanup(func() {
		_ = c.Close() // 尽力清理：异常退出时也要释放控制连接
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
			// PLAY 可能马上收到缓存的首个 SR，先让 Docker 建立两条 UDP 回程映射。
			p.send(0, []byte{0})
			p.send(1, binary.BigEndian.AppendUint32([]byte{0x80, 201, 0, 1}, 42))
			p.request("OPTIONS", "")
		}
		p.request("PLAY", "")
	}
	return p
}

// setup 分配测试端的 UDP 端口对，解析并核对服务端返回的通道或端口。
func (p *reportPeer) setup(mode string) {
	t := p.t
	transport := "RTP/AVP/TCP;unicast;interleaved=2-3"
	if mode == "udp" {
		a, b, port, err := rtsp.BindUDPPair(net.IPv4(127, 0, 0, 1))
		if err != nil {
			t.Fatal(err)
		}
		p.udp = [2]*net.UDPConn{a, b}
		t.Cleanup(func() {
			_ = a.Close() // 尽力清理：释放 RTP
			_ = b.Close() // 尽力清理：释放 RTCP
		})
		transport = fmt.Sprintf("RTP/AVP/UDP;unicast;client_port=%d-%d", port, port+1)
	}
	r := p.request("SETUP", "", [2]string{"Transport", transport})
	raw, ok := r.Header("Transport")
	if !ok {
		t.Fatal("缺少 Transport")
	}
	if mode == "udp" {
		_, ports, _ := strings.Cut(raw, "server_port=")
		var second int
		if n, err := fmt.Sscanf(ports, "%d-%d", &p.port, &second); err != nil || n != 2 || second != p.port+1 {
			t.Fatalf("UDP 端口错误 %s", raw)
		}
	} else if !strings.Contains(raw, "interleaved=2-3") {
		t.Fatal(raw)
	}
}

// request 跳过控制响应前的交织帧，确保 PAUSE 和 TEARDOWN 也读到真实的响应。
func (p *reportPeer) request(method, body string, h ...[2]string) *rtspwire.Response {
	p.t.Helper()
	u := p.url
	if method == "SETUP" {
		u += "/trackID=0"
	}
	if p.id != "" {
		h = append(h, [2]string{"Session", p.id})
	}
	p.seq++
	if err := p.c.Write(rtspwire.Request(method, u, p.seq, h, body)); err != nil {
		p.t.Fatal(err)
	}
	r, err := p.c.ReadControl(reportWait)
	if err != nil || r.Status != 200 {
		p.t.Fatalf("%s %v %+v", method, err, r)
	}
	if id, ok := r.Header("Session"); ok {
		p.id, _, _ = strings.Cut(id, ";")
	}
	return r
}

// send 使用协商好的两个端口或通道，模拟摄像头和播放器互发报告。
func (p *reportPeer) send(i int, b []byte) {
	p.t.Helper()
	if err := p.write(i, b); err != nil {
		p.t.Fatal(err)
	}
}

// write 让后台推流协程可以把网络错误交回测试线程。
func (p *reportPeer) write(i int, b []byte) error {
	var err error
	if p.port == 0 {
		err = p.c.Write(append([]byte{'$', byte(2 + i), byte(len(b) >> 8), byte(len(b))}, b...))
	} else {
		_, err = p.udp[i].WriteToUDP(b, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: p.port + i})
	}
	return err
}

// read 区分 RTP 与 RTCP，校验 TCP 交织顺序和 UDP 来源端口。
func (p *reportPeer) read(i int) []byte {
	p.t.Helper()
	if p.port == 0 {
		f, err := p.c.ReadFrame(reportIntervalWait)
		if err != nil || f.Channel != 2+i {
			p.t.Fatalf("期望通道 %d，收到 %d，错误 %v", 2+i, f.Channel, err)
		}
		return f.Data
	}
	c := p.udp[i]
	if err := c.SetReadDeadline(time.Now().Add(reportIntervalWait)); err != nil {
		p.t.Fatal(err)
	}
	buf := make([]byte, 1500)
	n, src, err := c.ReadFromUDP(buf)
	if err != nil || src.Port != p.port+i {
		p.t.Fatalf("期望端口 %d，收到 %v，错误 %v", p.port+i, src, err)
	}
	return buf[:n]
}

// audio 发送可独立解码的 20 毫秒 PCMA，序号和时间戳保持一一对应。
func (p *reportPeer) audio(seq uint16) error {
	b, err := (&rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 8, SSRC: reportSSRC, SequenceNumber: seq, Timestamp: uint32(seq) * 160}, Payload: make([]byte, 160)}).Marshal()
	if err != nil {
		return err
	}
	return p.write(0, b)
}

// report 让独立的 Pion 解析器校验报告及随后的 CNAME，防止服务端自测自证。
func (p *reportPeer) report() rtcp.Packet {
	p.t.Helper()
	pkts, err := rtcp.Unmarshal(p.read(1))
	if err != nil || len(pkts) != 1 {
		p.t.Fatalf("报告错误 %v %+v", err, pkts)
	}
	var desc rtcp.SourceDescription
	if err := desc.Unmarshal(p.read(1)); err != nil || len(desc.Chunks) != 1 || desc.Chunks[0].Source != reportSSRC || len(desc.Chunks[0].Items) == 0 || desc.Chunks[0].Items[0].Type != rtcp.SDESCNAME {
		p.t.Fatalf("SDES 错误 %v %+v", err, desc)
	}
	return pkts[0]
}

// checkSender 核对首个 SR 和实际转出的首包。官方统计字节包含 RTP 固定头。
func (p *reportPeer) checkSender() {
	sr, ok := p.report().(*rtcp.SenderReport)
	var pkt rtp.Packet
	if err := pkt.Unmarshal(p.read(0)); err != nil || !ok || sr.SSRC != reportSSRC || pkt.SSRC != sr.SSRC || sr.RTPTime != pkt.Timestamp || sr.PacketCount != 1 || sr.OctetCount != uint32(pkt.MarshalSize()) {
		p.t.Fatalf("SR %+v，RTP %+v，错误 %v", sr, pkt.Header, err)
	}
	p.t.Logf("SR %+v", sr)
	rr, err := (&rtcp.ReceiverReport{SSRC: 42, Reports: []rtcp.ReceptionReport{{SSRC: sr.SSRC, LastSenderReport: uint32(sr.NTPTime >> 16), TotalLost: 1}}}).Marshal()
	if err != nil {
		p.t.Fatal(err)
	}
	p.send(1, rr)
	p.send(1, rr)
}

// stream 持续推流直到主动停止，避免官方 PLAY 等待下一包。故意跳过序号 15 验证丢包率。
func (p *reportPeer) stream() func() {
	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		tick := time.NewTicker(40 * time.Millisecond)
		defer tick.Stop()
		for seq := uint16(11); ; seq++ {
			select {
			case <-stop:
				done <- nil
				return
			case <-tick.C:
				if seq != 15 {
					if err := p.audio(seq); err != nil {
						done <- err
						return
					}
				}
			}
		}
	}()
	finish := sync.OnceFunc(func() {
		close(stop)
		if err := <-done; err != nil {
			p.t.Error(err)
		}
	})
	p.t.Cleanup(finish)
	return finish
}

// checkReceiver 等待五秒报告周期后核对丢包、序号和上一次 SR。
func (p *reportPeer) checkReceiver() {
	rr, ok := p.report().(*rtcp.ReceiverReport)
	if !ok || rr.SSRC != reportSSRC+1 || len(rr.Reports) != 1 {
		p.t.Fatalf("RR %+v", rr)
	}
	r := rr.Reports[0]
	p.t.Logf("RR %+v", rr)
	if r.SSRC != reportSSRC || r.TotalLost != 1 || r.LastSequenceNumber <= 15 || r.FractionLost != uint8(256/(r.LastSequenceNumber-9)) || r.LastSenderReport != (reportNTP>>16)&0xffffffff || r.Delay == 0 {
		p.t.Fatalf("RR 反馈不符 %+v", r)
	}
}

// TestRTSPReports 对同一路真实发布和播放双向验证 SR、RR，暂停跨过保活时间后恢复。
func TestRTSPReports(t *testing.T) {
	for _, mode := range []string{"tcp", "udp"} {
		t.Run(mode, func(t *testing.T) {
			srv := reportServer(t)
			addr := harness.ServerAddr(srv, srv.Ports().RTSP)
			pub := openReportPeer(t, addr, mode, true)
			if err := pub.audio(10); err != nil {
				t.Fatal(err)
			}
			sr, err := (&rtcp.SenderReport{SSRC: reportSSRC, NTPTime: reportNTP, RTPTime: 1600, PacketCount: 1, OctetCount: 172}).Marshal()
			if err != nil {
				t.Fatal(err)
			}
			pub.send(1, sr)
			stop := pub.stream()
			view := openReportPeer(t, addr, mode, false)
			waitReader(t, srv, "report138")
			view.checkSender()
			view.request("PAUSE", "")
			pub.send(1, sr)
			pub.checkReceiver()
			view.request("PLAY", "")
			waitReader(t, srv, "report138")
			view.request("TEARDOWN", "")
			shellWaitFor(t, "读者注销", func() bool {
				return shellAPI(t, srv, "getMediaInfo", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", "report138")["readerCount"] == float64(0)
			})
			stop()
			pub.request("TEARDOWN", "")
			if mode == "udp" && srv.Target() == harness.TargetGo {
				view.rebind()
				pub.rebind()
			}
		})
	}
}

// rebind 本地进程结束会话后重新独占两个端口，Docker 发布的端口只能在容器销毁后释放。
func (p *reportPeer) rebind() {
	for i := range 2 {
		shellWaitFor(p.t, "端口回收", func() bool {
			c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: p.port + i})
			if err != nil {
				return false
			}
			if err := c.Close(); err != nil {
				p.t.Fatal(err)
			}
			return true
		})
	}
}

// reportServer 把握手设为一秒、保活设为两秒，让持续发包、暂停和握手能区分开。
func reportServer(t *testing.T) harness.Server {
	return harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		{Section: "rtsp", Key: "handshakeSecond", Value: "1"},
		{Section: "rtsp", Key: "keepAliveSecond", Value: "2"},
	}})
}
