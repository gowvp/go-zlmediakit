package rtsp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/auth"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/conn"
	"github.com/pion/rtcp"
	pion "github.com/pion/rtp"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// TestClientURL 检查地址无效时提前返回，并保留默认端口和查询串的原始形式。
func TestClientURL(t *testing.T) {
	for _, raw := range []string{"", "rtsp://", "http://camera", "rtsp://host:0", "rtsp://host:65536", "rtsp://host/a\rb", "rtsp://host/" + strings.Repeat("a", clientURLLimit)} {
		if _, err := ParseClientURL(raw); err == nil {
			t.Errorf("接受非法地址 %q", raw)
		}
	}
	u, err := ParseClientURL("rtsps://admin:p%40ss@[::1]/live/1?token=a%2Bb")
	if err != nil || u.address() != "[::1]:322" || u.Raw != "rtsps://[::1]/live/1?token=a%2Bb" || u.Password != "p@ss" {
		t.Fatalf("地址未正确拆分 %v", err)
	}
	u, err = ParseClientURL("rtsp://cam:554/live/ch1")
	if err != nil || u.Raw != "rtsp://cam:554/live/ch1" || u.Port != 554 {
		t.Fatal("显式端口丢失")
	}
}

// peerFrames 只提供序列头，随后阻塞，检测推流断线能否打断源读取。
type peerFrames struct{ n, closed int }

// MetaData 用配置帧建轨，覆盖源缺少元数据的情况。
func (f *peerFrames) MetaData() (any, bool) { return nil, false }

// ReadPacket 送出两条真实配置，随后只等待取消。
func (f *peerFrames) ReadPacket(ctx context.Context) (uint8, uint32, []byte, error) {
	f.n++
	switch f.n {
	case 1:
		return rtmp.TypeVideo, 0, w.H264Config(), nil
	case 2:
		return rtmp.TypeAudio, 0, w.AACConfig(), nil
	}
	<-ctx.Done()
	return 0, 0, nil, context.Cause(ctx)
}

// SetMetaData 收到描述后继续握手，断开时另查关闭次数。
func (f *peerFrames) SetMetaData(any) error { return nil }

// WritePacket 只统计配置包，因为对端在播放后立即中断。
func (f *peerFrames) WritePacket(uint8, uint32, []byte) error { f.n++; return nil }

// Close 记录每次运行对应的释放次数，防止重复清理。
func (f *peerFrames) Close() error { f.closed++; return nil }

// 允许超长：两次复用同一个监听端口和客户端，检查每轮结束后的连接状态。
// TestClientAuthReuse 两次使用同一对象，检查鉴权、并发访问和断线时会话状态不会互相污染。
func TestClientAuthReuse(t *testing.T) {
	for _, op := range []string{"pull", "push"} {
		for _, mode := range []string{"basic", "digest", "wrong", "cancel", "timeout"} {
			t.Run(op+"/"+mode, func(t *testing.T) {
				t.Parallel()
				ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					_ = ln.Close() // 尽力清理：回收本用例的随机监听端口
				}()
				password := "pw"
				if mode == "wrong" {
					password = "wrong"
				}
				raw := "rtsp://cam:" + password + "@" + ln.Addr().String() + "/live/1"
				pull, push := NewPuller(raw), NewPusher(raw)
				for range 2 {
					f := &peerFrames{}
					timeout := 2 * time.Second
					if mode == "timeout" {
						timeout = 150 * time.Millisecond
					}
					ctx, cancel := context.WithTimeout(t.Context(), timeout)
					done := make(chan error, 1)
					go func() {
						if op == "push" {
							done <- push.Run(ctx, f)
						} else {
							done <- pull.Run(ctx, f)
						}
					}()
					testClientPeer(t, ln, mode, cancel)
					select {
					case err := <-done:
						checkClientExit(t, mode, err)
					case <-time.After(time.Second):
						cancel()
						t.Fatal("断开或取消后没有退出")
					}
					cancel()
					if op == "pull" && f.closed != 1 {
						t.Fatalf("关闭次数 %d", f.closed)
					}
				}
			})
		}
	}
}

// checkClientExit 区分网络中断、鉴权失败和超时，避免拿超时冒充鉴权成功。
func checkClientExit(t *testing.T, mode string, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("提前成功")
	}
	switch mode {
	case "wrong":
		if !strings.Contains(err.Error(), "401") {
			t.Fatal(err)
		}
	case "cancel":
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case "timeout":
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	default:
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
}

// 允许超长：把同一条连接的握手、鉴权和中断放在一起，便于核对命令顺序。
// testClientPeer 以本机 TCP 连接复现静默、401 和播放中断，读写共用一条有界的连接。
func testClientPeer(t *testing.T, ln *net.TCPListener, mode string, cancel context.CancelFunc) {
	t.Helper()
	if err := ln.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = c.Close() // 尽力清理：模拟设备中断连接
	}()
	if err := c.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	wire := conn.NewConn(bufio.NewReader(c), c)
	for i := range 8 {
		req, err := wire.ReadRequest()
		if err != nil {
			t.Fatal(err)
		}
		if req.URL.User != nil {
			t.Fatal("请求行泄露凭据")
		}
		if mode == "cancel" || mode == "timeout" {
			if mode == "cancel" {
				cancel()
			}
			if _, err := wire.Read(); err == nil || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("未按时断开 %v", err)
			}
			return
		}
		res := authReply(t, req, i, mode)
		if err := wire.WriteResponse(res); err != nil {
			t.Fatal(err)
		}
		if i > 0 && (mode == "wrong" || req.Method == base.Play || req.Method == base.Record) {
			return
		}
	}
	t.Fatal("握手命令过多")
}

// authReply 每条后续命令都重新验证 URI 和凭据，确保客户端没有漏发鉴权头。
func authReply(t *testing.T, req *base.Request, i int, mode string) *base.Response {
	t.Helper()
	h := base.Header{"CSeq": req.Header["CSeq"]}
	res := &base.Response{StatusCode: base.StatusOK, Header: h}
	if i == 0 || mode == "wrong" {
		res.StatusCode = base.StatusUnauthorized
		h["WWW-Authenticate"] = base.HeaderValue{MakeChallenge("test", mode == "basic", "1234")}
		if i == 0 {
			return res
		}
	}
	if err := auth.Verify(req, "cam", "pw", nil, "test", "1234"); (err != nil) != (mode == "wrong") {
		t.Fatalf("%s 鉴权失败 %v", req.Method, err)
	}
	switch req.Method {
	case base.Describe:
		h["Content-Type"] = base.HeaderValue{"application/sdp"}
		res.Body = []byte("v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=cam\r\nt=0 0\r\na=control:*\r\nm=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=control:trackID=0\r\n")
	case base.Setup:
		h["Transport"] = req.Header["Transport"]
		h["Session"] = base.HeaderValue{"abcd"}
	}
	return res
}

// rawCalibrateSink 记录 WriteRTP 收到的首个包以验证 NTP 时间戳校准。
type rawCalibrateSink struct {
	gotPkt chan *rtp.Packet
}

// WantRTP 要求直通原始 RTP 数据包。
func (s *rawCalibrateSink) WantRTP() bool { return true }

// SetSDP 接收远端 SDP 描述信息。
func (s *rawCalibrateSink) SetSDP(string) error { return nil }

// SetMetaData 接收转封装元数据（直通模式下忽略）。
func (s *rawCalibrateSink) SetMetaData(any) error { return nil }

// WritePacket 写入转封装媒体包（直通模式下忽略）。
func (s *rawCalibrateSink) WritePacket(uint8, uint32, []byte) error { return nil }

// Close 释放测试 Sink 资源。
func (s *rawCalibrateSink) Close() error { return nil }

// WriteRTP 记录收到的直通 RTP 报文供测试断言。
func (s *rawCalibrateSink) WriteRTP(p *rtp.Packet, start bool) {
	select {
	case s.gotPkt <- p:
	default:
	}
}

// 允许超长：模拟真实 RTSP 服务端与客户端完整握手交互并校验直通时间戳校准。
// TestPuller_RawNtpCalibratesFromSenderReport 覆盖 M3：Puller 从真实 TCP 连接接收上游 RTCP SR 后，
// 直通的原始 RTP 包根据 SR 建立的映射进行 NTP 时间戳校准（若禁用 r.c != nil 分支则测试变红，杀死 M3 变异）。
func TestPuller_RawNtpCalibratesFromSenderReport(t *testing.T) {
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = ln.Close() // 尽力清理：关闭监听端口
	}()

	port := ln.Addr().(*net.TCPAddr).Port
	rawURL := fmt.Sprintf("rtsp://127.0.0.1:%d/live/test", port)

	srBaseTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ntpSecs := uint64(srBaseTime.Unix()) + 2208988800
	srNTPTime := (ntpSecs << 32)
	srRTPTime := uint32(90000)
	srBytes, err := (&rtcp.SenderReport{
		SSRC:        0x11223344,
		NTPTime:     srNTPTime,
		RTPTime:     srRTPTime,
		PacketCount: 100,
		OctetCount:  10000,
	}).Marshal()
	if err != nil {
		t.Fatal(err)
	}

	rtpBytes, err := (&pion.Packet{
		Header: pion.Header{
			PayloadType:    96,
			SequenceNumber: 1,
			Timestamp:      srRTPTime + 90000,
			SSRC:           0x11223344,
		},
		Payload: []byte{0x67, 0x42, 0x00, 0x1f},
	}).Marshal()
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		wire := conn.NewConn(bufio.NewReader(c), c)

		for {
			req, err := wire.ReadRequest()
			if err != nil {
				return
			}
			h := base.Header{"CSeq": req.Header["CSeq"]}
			res := &base.Response{StatusCode: base.StatusOK, Header: h}

			switch req.Method {
			case base.Options:
				h["Public"] = base.HeaderValue{"OPTIONS, DESCRIBE, SETUP, PLAY"}
				if err := wire.WriteResponse(res); err != nil {
					return
				}
			case base.Describe:
				h["Content-Type"] = base.HeaderValue{"application/sdp"}
				res.Body = []byte("v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=cam\r\nt=0 0\r\na=control:*\r\nm=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=control:trackID=0\r\n")
				if err := wire.WriteResponse(res); err != nil {
					return
				}
			case base.Setup:
				h["Transport"] = req.Header["Transport"]
				h["Session"] = base.HeaderValue{"session1"}
				if err := wire.WriteResponse(res); err != nil {
					return
				}
			case base.Play:
				h["Session"] = base.HeaderValue{"session1"}
				if err := wire.WriteResponse(res); err != nil {
					return
				}
				rtpBytes1, err := (&pion.Packet{
					Header: pion.Header{
						PayloadType:    96,
						SequenceNumber: 1,
						Timestamp:      srRTPTime,
						SSRC:           0x11223344,
					},
					Payload: []byte{0x67, 0x42, 0x00, 0x1f},
				}).Marshal()
				if err != nil {
					return
				}
				// 1. 先发首个 RTP 包登记 remoteSSRC
				rtpFrame1 := append([]byte{'$', 0, byte(len(rtpBytes1) >> 8), byte(len(rtpBytes1))}, rtpBytes1...)
				if _, err := c.Write(rtpFrame1); err != nil {
					return
				}
				time.Sleep(10 * time.Millisecond)

				// 2. 发送 RTCP SR (Channel 1)，绑定该 SSRC
				srFrame := append([]byte{'$', 1, byte(len(srBytes) >> 8), byte(len(srBytes))}, srBytes...)
				if _, err := c.Write(srFrame); err != nil {
					return
				}
				time.Sleep(10 * time.Millisecond)

				// 3. 发送第二个 RTP 包，Timestamp 增加 90000（即恰好 1 秒）
				rtpFrame := append([]byte{'$', 0, byte(len(rtpBytes) >> 8), byte(len(rtpBytes))}, rtpBytes...)
				if _, err := c.Write(rtpFrame); err != nil {
					return
				}
				for {
					if _, err := wire.ReadRequest(); err != nil {
						return
					}
				}
			default:
				if err := wire.WriteResponse(res); err != nil {
					return
				}
			}
		}
	}()

	sink := &rawCalibrateSink{gotPkt: make(chan *rtp.Packet, 10)}
	puller := NewPuller(rawURL)

	go func() {
		_ = puller.Run(ctx, sink) // 尽力清理：拉流客户端后台运行
	}()

	// 第一个包是在收到 SR 前发出的，丢弃；取第二个包（在收到 SR 之后发出）
	var p *rtp.Packet
	for range 2 {
		select {
		case p = <-sink.gotPkt:
		case <-ctx.Done():
			t.Fatal("等待直通包超时")
		}
	}

	expectedNtpMS := uint64(srBaseTime.Add(time.Second).UnixMilli())
	if p.NtpStamp != expectedNtpMS {
		t.Fatalf("直通包未按 RTCP SR 校准: 期望 NTP 毫秒 %d，实际 %d (相差 %d ms)",
			expectedNtpMS, p.NtpStamp, int64(p.NtpStamp)-int64(expectedNtpMS))
	}
}
