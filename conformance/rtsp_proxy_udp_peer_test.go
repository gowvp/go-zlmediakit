package conformance

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/conn"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/bluenviron/gortsplib/v5/pkg/headers"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

// udpPeer 只协商一条视频轨，用控制连接和实际打洞包核实拉流端的传输方式。
type udpPeer struct {
	*remoteClip
	raw    string
	reject string
	rtp    *net.UDPConn
	port   int
	done   chan error
	ports  [][2]int
	trace  []string
}

// newUDPPeer 每次分配独立的控制端口和 UDP 端口对，官方版通过 Docker 的宿主地址回连。
func newUDPPeer(t *testing.T, srv harness.Server, clip *remoteClip, scene string) *udpPeer {
	t.Helper()
	host, ip := "127.0.0.1", net.IPv4(127, 0, 0, 1)
	if srv.Target() == harness.TargetOracle {
		host, ip = "host.docker.internal", net.IPv4zero
	}
	udp, rtcp, port, err := rtsp.BindUDPPair(ip)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := errors.Join(udp.Close(), rtcp.Close()); err != nil {
			t.Error(err)
		}
	})
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: ip})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := l.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := l.SetDeadline(time.Now().Add(shellPollTimeout)); err != nil {
		t.Fatal(err)
	}
	p := &udpPeer{remoteClip: clip, reject: scene, rtp: udp, port: port, done: make(chan error, 1)}
	p.raw = fmt.Sprintf("rtsp://%s:%d/live/none", host, l.Addr().(*net.TCPAddr).Port)
	go func() { p.done <- p.serve(l) }()
	return p
}

// serve 重试用例第二次连接才拒绝 PLAY，区分成功后的断流和建连失败的重试次数。
func (p *udpPeer) serve(l net.Listener) error {
	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		err = errors.Join(p.session(c), c.Close())
		if err != nil {
			return err
		}
		switch p.reject {
		case "retry":
			p.reject = "play"
		case "delete":
			p.reject = "readd"
		default:
			return nil
		}
	}
}

// 允许超长：各条命令共用一次读写循环，保留拒绝时的原始请求顺序。
// session 读到对方断开才返回，保证删除后不再使用原来的控制连接。
func (p *udpPeer) session(c net.Conn) error {
	if err := c.SetDeadline(time.Now().Add(shellPollTimeout)); err != nil {
		return err
	}
	wire := conn.NewConn(bufio.NewReader(c), c)
	teardown := false
	for {
		msg, err := wire.Read()
		if errors.Is(err, io.EOF) || (teardown && errors.Is(err, syscall.ECONNRESET)) {
			return nil
		}
		if err != nil {
			return err
		}
		req, ok := msg.(*base.Request)
		if !ok {
			return fmt.Errorf("收到非 RTSP 请求 %T", msg)
		}
		p.trace = append(p.trace, string(req.Method))
		res := &base.Response{StatusCode: base.StatusOK, Header: base.Header{"CSeq": req.Header["CSeq"]}}
		switch req.Method {
		case base.Options:
			res.Header["Public"] = base.HeaderValue{"OPTIONS, DESCRIBE, SETUP, PLAY, TEARDOWN"}
		case base.Describe:
			res.Header["Content-Type"] = base.HeaderValue{"application/sdp"}
			res.Body = []byte(p.sdp)
			if p.reject == "describe" {
				res.StatusCode = base.StatusNotFound
				res.Body = nil
			}
		case base.Setup:
			if err := p.setup(req, res); err != nil {
				return err
			}
		case base.Play:
			res.Header["Session"] = base.HeaderValue{"nodata27"}
			if p.reject == "play" {
				res.StatusCode = base.StatusMethodNotValidInThisState
			}
		}
		if err := wire.WriteResponse(res); err != nil {
			return err
		}
		// TEARDOWN 应答成功后，对端直接 reset 也表示正常关会话；之前的 reset 仍是错误。
		teardown = req.Method == base.Teardown
	}
}

// setup 检查传输协议和端口，不能让明确指定的 UDP 请求切到 TCP 后还通过测试。
func (p *udpPeer) setup(req *base.Request, res *base.Response) error {
	raw := req.Header["Transport"]
	var tr headers.Transport
	if err := tr.Unmarshal(raw); err != nil {
		return err
	}
	if tr.Protocol != headers.TransportProtocolUDP || tr.ClientPorts == nil || tr.ClientPorts[0] < 1 || tr.ClientPorts[1] != tr.ClientPorts[0]+1 {
		return fmt.Errorf("不是 UDP 端口对 %q", raw)
	}
	p.ports = append(p.ports, *tr.ClientPorts)
	if p.reject == "transport" {
		res.StatusCode = base.StatusUnsupportedTransport
		return nil
	}
	res.Header["Session"] = base.HeaderValue{"nodata27"}
	res.Header["Transport"] = base.HeaderValue{fmt.Sprintf("%s;server_port=%d-%d", strings.Join(raw, ","), p.port, p.port+1)}
	return nil
}

// send 在测试指定的时刻才开始送真实 H264 数据，按打洞地址回包以兼容 Docker 端口映射。
func (p *udpPeer) send(ctx context.Context) error {
	if err := p.rtp.SetReadDeadline(time.Now().Add(remoteWait)); err != nil {
		return err
	}
	_, dst, err := p.rtp.ReadFromUDP(make([]byte, 2048))
	if err != nil {
		return err
	}
	enc := rtph264.Encoder{PayloadType: 96, PacketizationMode: 1, SSRC: new(uint32(rtpDepSSRC)), InitialSequenceNumber: new(uint16(1))}
	if err := enc.Init(); err != nil {
		return err
	}
	ticker := time.NewTicker(remotePeriod)
	defer ticker.Stop()
	for i, nal := range p.frames {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := p.sendFrame(&enc, dst, uint32(i+1)*9000, nal); err != nil {
				return err
			}
		}
	}
	return errors.New("录像发完后仍未收到停止信号")
}

// released 在进程仍存活时重新占用 Go 客户端的实际端口，避免服务退出替代理回收资源。
func (p *udpPeer) released(t *testing.T, srv harness.Server) []string {
	t.Helper()
	select {
	case err := <-p.done:
		t.Logf("RTSP %v 端口 %v 结束 %v", p.trace, p.ports, err)
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(remoteWait):
		t.Fatal("控制连接没有关闭")
	}
	if srv.Target() == harness.TargetGo {
		for _, pair := range p.ports {
			checkUDPPorts(t, pair)
		}
	}
	return p.trace
}

// checkUDPPorts 两个端口都要可以重新分配，避免只释放了 RTP 套接字。
func checkUDPPorts(t *testing.T, pair [2]int) {
	t.Helper()
	for _, port := range pair {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{Port: port})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// sendFrame 用标准的 FU-A 分片发送每个 IDR，避免单个 UDP 包超过客户端的 MTU 上限。
func (p *udpPeer) sendFrame(enc *rtph264.Encoder, dst *net.UDPAddr, ts uint32, nal []byte) error {
	packets, err := enc.Encode([][]byte{nal})
	if err != nil {
		return err
	}
	for _, pkt := range packets {
		pkt.Timestamp = ts
		data, err := pkt.Marshal()
		if err != nil {
			return err
		}
		if _, err := p.rtp.WriteToUDP(data, dst); err != nil {
			return err
		}
	}
	return nil
}

// udpPlaybackTrace 严格核对两端的完整控制序列，协商和回收再与金样比较。
// 默认 Session 的保活周期有已知差异。7.5 秒内官方多发一次 OPTIONS，Go 客户端的默认周期是 30 秒。
func udpPlaybackTrace(t *testing.T, srv harness.Server, trace []string) []string {
	t.Helper()
	want := []string{"OPTIONS", "DESCRIBE", "SETUP", "PLAY", "TEARDOWN"}
	if srv.Target() == harness.TargetOracle {
		want = slices.Insert(want, 4, "OPTIONS")
	}
	if !slices.Equal(trace, want) {
		t.Fatalf("控制命令 %v，期望 %v", trace, want)
	}
	return append(slices.Clone(trace[:4]), trace[len(trace)-1])
}
