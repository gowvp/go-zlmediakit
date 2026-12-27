package webrtc

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"maps"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	pion "github.com/pion/webrtc/v4"
)

const (
	// feedbackTimeout 只限制本地 ICE 和反馈等待，收到目标事件就继续。
	feedbackTimeout = 4 * time.Second
	// feedbackHost 使用回环地址，测试不依赖外部信令服务。
	feedbackHost = "127.0.0.1"
)

// feedbackManager 预先绑定系统分配的 UDP 端口，推拉会话共用生产的单端口复用器。
func feedbackManager(t *testing.T, remb string) *Manager {
	t.Helper()
	conn, err := net.ListenPacket("udp4", feedbackHost+":0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.New()
	udp := ice.NewUDPMuxDefault(ice.UDPMuxParams{UDPConn: conn})
	ctx, stop := context.WithCancel(t.Context())
	m := &Manager{cfg: cfg, udp: udp, ctx: ctx, stop: stop, active: make(map[string]*player)}
	t.Cleanup(m.Close)
	settings := map[string]string{KeyPort: strconv.Itoa(conn.LocalAddr().(*net.UDPAddr).Port), KeyTCPPort: "0", KeyRembBitRate: remb, KeyMaxRtpCacheSize: "2", KeyNackMaxCount: "1"}
	if _, err = cfg.Update(settings, nil, filepath.Join(t.TempDir(), "config.ini")); err != nil {
		t.Fatal(err)
	}
	return m
}

// feedbackPeer 主动发送 TWCC 扩展，确保反馈来自实际协商和媒体输入。
func feedbackPeer(t *testing.T) *pion.PeerConnection {
	t.Helper()
	var se pion.SettingEngine
	se.SetIncludeLoopbackCandidate(true)
	se.SetNetworkTypes([]pion.NetworkType{pion.NetworkTypeUDP4})
	me, ir := &pion.MediaEngine{}, &interceptor.Registry{}
	if err := me.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}
	if err := pion.RegisterDefaultInterceptors(me, ir); err != nil {
		t.Fatal(err)
	}
	if err := pion.ConfigureTWCCHeaderExtensionSender(me, ir); err != nil {
		t.Fatal(err)
	}
	pc, err := pion.NewAPI(pion.WithSettingEngine(se), pion.WithMediaEngine(me), pion.WithInterceptorRegistry(ir)).NewPeerConnection(pion.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pc.Close(); err != nil {
			t.Error(err)
		}
	})
	return pc
}

// feedbackConnect 等待实际 DTLS 握手完成再推帧，避免握手期间丢失第一个关键帧。
func feedbackConnect(t *testing.T, pc *pion.PeerConnection, answer func(string) (string, string, error)) string {
	t.Helper()
	ready := make(chan struct{}, 1)
	pc.OnConnectionStateChange(func(s pion.PeerConnectionState) {
		if s == pion.PeerConnectionStateConnected {
			select {
			case ready <- struct{}{}:
			default:
			}
		}
	})
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	_, sdp, err := answer(offer.SDP)
	if err != nil {
		t.Fatal(err)
	}
	if err = pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: sdp}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-time.After(feedbackTimeout):
		t.Fatal("连接超时", pc.ConnectionState())
	}
	return sdp
}

// feedbackPush 只发送一组含 IDR 的短视频，让迟入会客户端必须依赖媒体帧环。
// 允许超长：连续保留握手、发送和注册等待，调用者拿到的一定是这次推流创建的媒体源。
func feedbackPush(t *testing.T, m *Manager) (*pion.RTPSender, *media.Source) {
	t.Helper()
	pc := feedbackPeer(t)
	track, err := pion.NewTrackLocalStaticRTP(pion.RTPCodecCapability{MimeType: pion.MimeTypeH264, ClockRate: 90000}, "video", "cc")
	if err != nil {
		t.Fatal(err)
	}
	sender, err := pc.AddTrack(track)
	if err != nil {
		t.Fatal(err)
	}
	registry := media.NewRegistry(func() media.RegistryConfig { return media.RegistryConfig{} })
	req := PublishRequest{Registry: registry, Info: media.MediaInfo{MediaTuple: media.MediaTuple{App: "live", Stream: "cc"}}, Sock: media.SockInfo{LocalIP: feedbackHost}, Option: media.ProtocolOption{MaxTrack: 1, EnableRTSP: true}}
	answer := feedbackConnect(t, pc, func(offer string) (string, string, error) { return m.Push(req, Offer{SDP: offer}, nil) })
	if m.cfg.Snapshot().Uint64(KeyRembBitRate) != 0 && (strings.Contains(answer, "transport-wide-cc") || strings.Contains(answer, "transport-cc")) {
		t.Fatal("REMB 启用时仍声明 TWCC")
	}
	for i, raw := range []string{"6764000cacd94141fb0110000003001000000301e0f1429960", "68ebe3cb22c0", "658080", "418080", "418081", "418082", "418083"} {
		data, err := hex.DecodeString(raw)
		if err != nil {
			t.Fatal(err)
		}
		pkt := &rtp.Packet{Header: rtp.Header{Version: 2, Marker: true, SequenceNumber: uint16(i + 1), Timestamp: uint32(3000 * i)}, Payload: data}
		if err = track.WriteRTP(pkt); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.NewTimer(feedbackTimeout)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-deadline.C:
			t.Fatal("推流未注册")
		case <-tick.C:
			if src := registry.Find("rtsp", "", "live", "cc"); src != nil {
				return sender, src
			}
		}
	}
}

// feedbackPlay 先解密视频，再允许播放者请求下一帧，验证两条会话实际在使用同一来源。
// 允许超长：握手和首个关键帧校验需要共用同一连接，确认可用后才交给反馈测试。
func feedbackPlay(t *testing.T, m *Manager, src *media.Source) (*pion.PeerConnection, uint32) {
	t.Helper()
	pc := feedbackPeer(t)
	if _, err := pc.AddTransceiverFromKind(pion.RTPCodecTypeVideo, pion.RTPTransceiverInit{Direction: pion.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	tracks := make(chan *pion.TrackRemote, 1)
	pc.OnTrack(func(tr *pion.TrackRemote, _ *pion.RTPReceiver) { tracks <- tr })
	feedbackConnect(t, pc, func(offer string) (string, string, error) {
		return m.Play(src, feedbackHost, Offer{SDP: offer}, media.MediaInfo{}, nil)
	})
	select {
	case <-time.After(feedbackTimeout):
		t.Fatal("没有收到缓存视频")
	case tr := <-tracks:
		var dec codecs.H264Packet
		if err := tr.SetReadDeadline(time.Now().Add(feedbackTimeout)); err != nil {
			t.Fatal(err)
		}
		for {
			pkt, _, err := tr.ReadRTP()
			if err != nil {
				t.Fatal(err)
			}
			raw, err := dec.Unmarshal(pkt.Payload)
			if err != nil {
				t.Fatal(err)
			}
			if len(raw) < 5 {
				continue
			}
			t.Logf("NAL %x", raw[:5])
			switch raw[4] & 31 {
			case 1:
				t.Fatal("预测帧早于关键帧")
			case 5:
				return pc, pkt.SSRC
			}
		}
	}
	return nil, 0
}

// TestSessionFeedback 从播放器经真实 RTCP 请求关键帧，推流端必须收到指向自己 SSRC 的 PLI。
func TestSessionFeedback(t *testing.T) {
	m := feedbackManager(t, "0")
	sender, src := feedbackPush(t, m)
	pc, ssrc := feedbackPlay(t, m, src)
	waitFeedbackReports(t, sender, pc.GetReceivers()[0])
	requests := []rtcp.Packet{
		&rtcp.PictureLossIndication{SenderSSRC: 1, MediaSSRC: ssrc},
		&rtcp.FullIntraRequest{SenderSSRC: 1, FIR: []rtcp.FIREntry{{SSRC: ssrc, SequenceNumber: 1}}},
	}
	for _, request := range requests {
		if err := pc.WriteRTCP([]rtcp.Packet{request}); err != nil {
			t.Fatal(err)
		}
		for {
			pkts, _, err := sender.ReadRTCP()
			if err != nil {
				t.Fatalf("%T 未回传 PLI: %v", request, err)
			}
			if slices.ContainsFunc(pkts, func(pkt rtcp.Packet) bool {
				pli, ok := pkt.(*rtcp.PictureLossIndication)
				return ok && pli.MediaSSRC == uint32(sender.GetParameters().Encodings[0].SSRC)
			}) {
				t.Logf("%T 已转发到推流端", request)
				break
			}
		}
	}
}

// waitFeedbackReports 分别核对推流收到的 TWCC、RR 和播放收到的 SR，不能把协商声明当成反馈。
func waitFeedbackReports(t *testing.T, sender *pion.RTPSender, receiver *pion.RTPReceiver) {
	t.Helper()
	deadline := time.Now().Add(feedbackTimeout)
	if err := sender.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if err := receiver.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	var twcc, rr bool
	for !twcc || !rr {
		packets, _, err := sender.ReadRTCP()
		if err != nil {
			t.Fatal("推流反馈未到达", twcc, rr, err)
		}
		for _, p := range packets {
			switch r := p.(type) {
			case *rtcp.TransportLayerCC:
				twcc = r.PacketStatusCount > 0
			case *rtcp.ReceiverReport:
				rr = len(r.Reports) > 0
			}
		}
	}
	for {
		packets, _, err := receiver.ReadRTCP()
		if err != nil {
			t.Fatal("没有收到 SR", err)
		}
		for _, p := range packets {
			if sr, ok := p.(*rtcp.SenderReport); ok && sr.PacketCount > 0 {
				t.Log("TWCC、RR、SR 已到达")
				return
			}
		}
	}
}

// TestSessionREMB 通过 RR 驱动后续视频包，验证固定比特率只发给支持 REMB 的推流端。
func TestSessionREMB(t *testing.T) {
	m := feedbackManager(t, "800000")
	sender, src := feedbackPush(t, m)
	if src == nil {
		t.Fatal("未登记推流源")
	}
	if err := sender.SetReadDeadline(time.Now().Add(feedbackTimeout)); err != nil {
		t.Fatal(err)
	}
	track := sender.Track().(*pion.TrackLocalStaticRTP)
	for seq := uint16(8); ; seq++ {
		packets, _, err := sender.ReadRTCP()
		if err != nil {
			t.Fatal("没有收到 REMB", err)
		}
		for _, p := range packets {
			switch r := p.(type) {
			case *rtcp.TransportLayerCC:
				t.Fatal("REMB 开启后仍发 TWCC")
			case *rtcp.ReceiverEstimatedMaximumBitrate:
				if r.Bitrate != 800000 || !slices.Equal(r.SSRCs, []uint32{uint32(sender.GetParameters().Encodings[0].SSRC)}) {
					t.Fatal(r)
				}
				t.Log("推流端收到 REMB", r.Bitrate)
				return
			}
		}
		pkt := &rtp.Packet{Header: rtp.Header{Version: 2, Marker: true, SequenceNumber: seq, Timestamp: uint32(seq) * 3000}, Payload: []byte{0x41, 0x80}}
		if err = track.WriteRTP(pkt); err != nil {
			t.Fatal(err)
		}
	}
}

// feedbackConfig 先写入真实配置再创建反馈链，避免直接赋值绕开键名和单位转换。
func feedbackConfig(t *testing.T, values map[string]string) Settings {
	t.Helper()
	cfg := config.New()
	if _, err := cfg.Update(values, nil, filepath.Join(t.TempDir(), "config.ini")); err != nil {
		t.Fatal(err)
	}
	return LoadSettings(cfg.Snapshot())
}

// TestRetransmitWindow 在一个 NACK 里请求最旧和最新包，按 RTX 原序号判断旧包是否被配置淘汰。
// 允许超长：每组参数单独装配发送器并读完重发结果，避免混用其他窗口的缓存。
func TestRetransmitWindow(t *testing.T) {
	for _, tc := range []struct {
		size, ms uint32
		first    uint16
	}{{2, 5000, 100}, {128, 5000, 1}, {128, 100, 100}, {90, 5000, 100}} {
		cfg := feedbackConfig(t, map[string]string{
			"rtc.maxRtpCacheSize": strconv.Itoa(int(tc.size)),
			"rtc.maxRtpCacheMS":   strconv.Itoa(int(tc.ms)),
		})
		reg := &interceptor.Registry{}
		if err := configureFeedback(&pion.MediaEngine{}, reg, cfg); err != nil {
			t.Fatal(err)
		}
		chain, err := reg.Build("window")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := chain.Close(); err != nil {
				t.Error(err)
			}
		})
		info := &interceptor.StreamInfo{SSRC: 1, SSRCRetransmission: 2, PayloadType: 96, PayloadTypeRetransmission: 97, ClockRate: 90000, MimeType: pion.MimeTypeH264, RTCPFeedback: []interceptor.RTCPFeedback{{Type: "nack"}}}
		got := make(chan uint16, 2)
		w := chain.BindLocalStream(info, interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
			if h.SSRC == 2 && h.PayloadType == 97 {
				got <- binary.BigEndian.Uint16(p)
			}
			return len(p), nil
		}))
		for seq := uint16(1); seq <= 100; seq++ {
			if _, err := w.Write(&rtp.Header{Version: 2, SSRC: 1, PayloadType: 96, SequenceNumber: seq, Timestamp: uint32(seq) * 3000}, []byte{0x65, 0x80}, nil); err != nil {
				t.Fatal(err)
			}
		}
		requestRetransmit(t, chain)
		select {
		case seq := <-got:
			if seq != tc.first {
				t.Fatalf("maxRtpCacheSize=%d，maxRtpCacheMS=%d，第一个重传序号=%d，期望 %d", tc.size, tc.ms, seq, tc.first)
			}
		case <-time.After(feedbackTimeout):
			t.Fatal("未收到 RTX")
		}
	}
}

// requestRetransmit 通过与真实会话相同的 RTCP reader 调用 Pion 的 NACK 响应器。
func requestRetransmit(t *testing.T, chain interceptor.Interceptor) {
	t.Helper()
	n := rtcp.TransportLayerNack{SenderSSRC: 9, MediaSSRC: 1, Nacks: rtcp.NackPairsFromSequenceNumbers([]uint16{1, 100})}
	data, err := n.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	r := chain.BindRTCPReader(interceptor.RTCPReaderFunc(func(b []byte, a interceptor.Attributes) (int, interceptor.Attributes, error) {
		return copy(b, data), a, nil
	}))
	if _, _, err = r.Read(make([]byte, len(data)), nil); err != nil {
		t.Fatal(err)
	}
}

// TestFeedbackSettings 非法窗口不能导致 Pion 初始化失败或创建过大的缓冲区。
func TestFeedbackSettings(t *testing.T) {
	for _, v := range []uint32{0, 3, 65, ^uint32(0)} {
		s := Settings{MaxRtpCacheSize: v, NackMaxSize: v, NackMaxCount: v}
		api, err := NewAPI(s)
		if err != nil {
			t.Fatal(err)
		}
		pc, err := api.NewPeerConnection(pion.Configuration{})
		if err != nil {
			t.Fatal(v, err)
		}
		if err = pc.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// TestReceiveNACK 使用虚拟时钟跑完整个报告周期，检查接收窗口和单包重试次数确实影响 NACK。
// 允许超长：时钟、拦截器和结果收集必须放在同一轮虚拟时间测试内。
func TestReceiveNACK(t *testing.T) {
	for _, tc := range []struct{ size, count uint32 }{{64, 1}, {128, 2}} {
		cfg := feedbackConfig(t, map[string]string{
			"rtc.nackMaxSize":  strconv.Itoa(int(tc.size)),
			"rtc.nackMaxCount": strconv.Itoa(int(tc.count)),
		})
		synctest.Test(t, func(t *testing.T) {
			reg := &interceptor.Registry{}
			if err := configureFeedback(&pion.MediaEngine{}, reg, cfg); err != nil {
				t.Fatal(err)
			}
			chain, err := reg.Build("receive")
			if err != nil {
				t.Fatal(err)
			}
			nacks := make(chan *rtcp.TransportLayerNack, 32)
			chain.BindRTCPWriter(interceptor.RTCPWriterFunc(func(pkts []rtcp.Packet, _ interceptor.Attributes) (int, error) {
				for _, p := range pkts {
					if n, ok := p.(*rtcp.TransportLayerNack); ok {
						nacks <- n
					}
				}
				return len(pkts), nil
			}))
			feedNACKGaps(t, chain)
			deadline := time.NewTimer(time.Second)
			<-deadline.C
			if err := chain.Close(); err != nil {
				t.Fatal(err)
			}
			close(nacks)
			counts := map[uint16]uint32{}
			for n := range nacks {
				for _, pair := range n.Nacks {
					for _, seq := range pair.PacketList() {
						counts[seq]++
					}
				}
			}
			want := map[uint16]uint32{68: tc.count}
			if tc.size == 128 {
				want[2] = tc.count
			}
			if !maps.Equal(counts, want) {
				t.Fatalf("窗口 %d 收到 %v，期望 %v", cfg.NackMaxSize, counts, want)
			}
		})
	}
}

// feedNACKGaps 从 70 个包中去掉 2 和 68，两处缺口分别落在短窗口之外和之内。
func feedNACKGaps(t *testing.T, chain interceptor.Interceptor) {
	t.Helper()
	var seq uint16
	info := &interceptor.StreamInfo{SSRC: 1, PayloadType: 96, ClockRate: 90000, MimeType: pion.MimeTypeH264, RTCPFeedback: []interceptor.RTCPFeedback{{Type: "nack"}}}
	r := chain.BindRemoteStream(info, interceptor.RTPReaderFunc(func(b []byte, a interceptor.Attributes) (int, interceptor.Attributes, error) {
		h := rtp.Header{Version: 2, SSRC: 1, PayloadType: 96, SequenceNumber: seq}
		n, err := h.MarshalTo(b)
		return n, a, err
	}))
	for seq = 1; seq <= 70; seq++ {
		if seq == 2 || seq == 68 {
			continue
		}
		if _, _, err := r.Read(make([]byte, 64), nil); err != nil {
			t.Fatal(err)
		}
	}
}
