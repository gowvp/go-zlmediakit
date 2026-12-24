package conformance

import (
	"encoding/binary"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

const (
	// proxySRNTPSkewMS 是上游 SR 锚点故意偏离真实时间的毫秒数：
	// 服务端若透传锚点，下游 SR 与上游的换算差值接近 0；若改用自己的时钟，差值会接近这个偏移。
	proxySRNTPSkewMS = 60_000
	// proxySRWatch 是观众等待下游发送报告的时长，要覆盖服务端的报告发送间隔。
	proxySRWatch = 10 * time.Second
	// proxySRToleranceMS 是判断换算差值一致的容差：透传锚点时差值只有毫秒级量化误差，
	// 改用本地时钟时差值在几十秒量级，1 秒足以区分两种行为。
	proxySRToleranceMS = 1_000
	// ntpEpochOffsetMS 是 1900 到 1970 的毫秒数，RTCP 的 NTP 时间戳从 1900 年起算。
	ntpEpochOffsetMS = 2_208_988_800_000
	// proxyFirstPacketTimeout 是等观众第一个 RTP 包的上限，覆盖转封装模式等待关键帧的时间。
	proxyFirstPacketTimeout = 10 * time.Second
)

// proxyNTPFull 把毫秒换算成 RTCP 的 64 位 NTP 时间戳，低 32 位按毫秒折算成小数。
func proxyNTPFull(ms uint64) uint64 {
	return ms/1000<<32 | ms%1000*(1<<32)/1000
}

// proxyNTPMS 把 RTCP 的 64 位 NTP 时间戳换算回毫秒，毫秒精度对锚点差值比较足够。
func proxyNTPMS(full uint64) uint64 {
	return full>>32*1000 + full&(1<<32-1)*1000/(1<<32)
}

// proxySRSend 在交织通道 ch 上发一个 RTCP 发送报告，把 rtpStamp 锚定到 ntpMS。
// 报告按 RFC 3550 组包：头 8 字节（含 SSRC）、NTP 时间戳 8 字节、RTP 时间戳、包数与字节数。
func proxySRSend(t *testing.T, pub *rtspwire.Publisher, ch int, ssrc, rtpStamp uint32, ntpMS uint64) {
	t.Helper()
	sr := make([]byte, 28)
	sr[0], sr[1] = 0x80, 200
	binary.BigEndian.PutUint16(sr[2:], 6)
	binary.BigEndian.PutUint32(sr[4:], ssrc)
	binary.BigEndian.PutUint64(sr[8:], proxyNTPFull(ntpMS))
	binary.BigEndian.PutUint32(sr[16:], rtpStamp)
	if err := pub.SendInterleaved(ch, sr); err != nil {
		t.Fatal(err)
	}
}

// proxySRParse 从发送报告里解出 NTP 毫秒与 RTP 时间戳；格式不对时 ok 为假。
func proxySRParse(d []byte) (ntpMS uint64, rtp uint32, ok bool) {
	if len(d) < 28 || d[1] != 200 {
		return 0, 0, false
	}
	return proxyNTPMS(binary.BigEndian.Uint64(d[8:16])), binary.BigEndian.Uint32(d[16:20]), true
}

// proxySRSetup 推一路「视频加音频」的上游、加代理并等它在线，返回推流端、发送器和收尾函数。
// 后台喂流保持运行，观众是在流的中途接入的，这正是起播规则要观察的场景。
func proxySRSetup(t *testing.T, srv harness.Server, pc proxyDirectCase) (*rtspwire.Publisher, *proxyDirectSender, func()) {
	t.Helper()
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	sdp := proxyDirectSDP(pc)
	pub, err := rtspwire.NewPublisher(addr, "rtsp://"+addr+"/live/camera")
	if err != nil {
		t.Fatal(err)
	}
	if !pub.Announce(sdp) || pub.SetupAll(sdp) != 2 || !pub.Record() {
		t.Fatalf("推流握手失败 %+v", pub.Steps)
	}
	s := &proxyDirectSender{t: t, pub: pub, c: pc, sentPkts: map[int][][]byte{}}
	stopFeed := s.feed(t.Context())
	add := shellAPI(t, srv, "addStreamProxy", "vhost", "__defaultVhost__", "app", "live", "stream", "relay",
		"url", "rtsp://"+addr+"/live/camera", "rtp_type", "0", "retry_count", "0", "enable_hls", "0", "enable_mp4", "0")
	if add["code"] != float64(0) {
		t.Fatalf("添加代理失败 %v", add)
	}
	shellWaitFor(t, "代理 rtsp 流在线", func() bool { return proxyDirectOnline(t, srv) })
	return pub, s, func() {
		stopFeed()
		_ = pub.Close() // 尽力清理：用例结束后的推流连接收尾
	}
}

// proxySRViewer 让一个观众接入代理流，两条轨道都按 SDP 顺序建立，返回播放端与 RTP 通道号。
func proxySRViewer(t *testing.T, srv harness.Server) (*rtspwire.Player, []int) {
	t.Helper()
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	p, err := rtspwire.NewPlayer(addr, "rtsp://"+addr+"/live/relay")
	if err != nil {
		t.Fatal(err)
	}
	relaySDP, base, err := p.Describe()
	if err != nil {
		t.Fatal(err)
	}
	channels, controls := proxyDirectSetup(t, p, base, relaySDP)
	if len(channels) != len(controls) {
		t.Fatalf("代理流轨道数异常 %d %d", len(channels), len(controls))
	}
	if err := p.Play(base); err != nil {
		t.Fatal(err)
	}
	return p, channels
}

// proxySRReadFrame 在时限内读下一帧，读超时只是暂时没有数据继续等，其他错误原样返回。
func proxySRReadFrame(p *rtspwire.Player, window time.Duration) (rtspwire.RTPFrame, error) {
	deadline := time.Now().Add(window)
	for {
		f, err := p.ReadFrame(time.Until(deadline))
		if err == nil {
			return f, nil
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() && time.Now().Before(deadline) {
			continue
		}
		return f, err
	}
}

// TestRTSPProxySRDelta 核对拉流代理直通模式的 NTP 基准传递：上游先发一个已知锚点的 RTCP 发送报告，
// 观众再读代理发来的下游发送报告，两个报告的「NTP 时间 − RTP 时间换算」差值应当一致（只比差值，不比绝对时间）。
// 服务端若不透传上游锚点而改用本地时钟，差值会偏离上游锚点固定的偏移量，一眼可辨。
func TestRTSPProxySRDelta(t *testing.T) {
	c := harness.NewCase(t, harness.CaseOptions{
		NeedsLocal: true, Name: "TestRTSPProxySRDelta",
		Mutates: "同一台服务既当上游又当代理，观众读下游 RTCP 发送报告", Start: harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
			{Section: "protocol", Key: "add_mute_audio", Value: "0"},
			{Section: "protocol", Key: "modify_stamp", Value: "0"},
			{Section: "rtsp", Key: "directProxy", Value: "1"},
		}},
	})
	c.Doc("SR NTP 差值", func(srv harness.Server) (any, error) {
		return proxySRDeltaObserve(t, srv)
	})
}

// proxySRDeltaObserve 完成发锚点、接观众、读下游发送报告的全过程，返回差值是否在容差内。
func proxySRDeltaObserve(t *testing.T, srv harness.Server) (any, error) {
	pub, s, cleanup := proxySRSetup(t, srv, proxyDirectCases()[0])
	defer cleanup()
	// 上游锚点：当前视频时间戳对应「真实时间减去固定偏移」，偏移量让两种行为在差值上可分辨。
	anchorRTP := uint32(s.vFrame) * rtpDepFrameTS
	anchorNTP := uint64(time.Now().UnixMilli()) + ntpEpochOffsetMS - proxySRNTPSkewMS
	proxySRSend(t, pub, 1, proxyDirectVideoSSRC, anchorRTP, anchorNTP)
	p, channels := proxySRViewer(t, srv)
	defer func() {
		_ = p.Close() // 尽力清理：用例结束后的连接收尾
	}()
	watchDeadline := time.Now().Add(proxySRWatch)
	// 取观察窗内最后一个发送报告判断：自代理结构里拉流端要等服务端周期报告才能拿到上游锚定，
	// 观众接入之初的报告可能还是锚定前的基准，稳态行为才反映服务端是否透传锚点。
	var diff int64
	var seen bool
	for {
		f, err := proxySRReadFrame(p, time.Until(watchDeadline))
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				break // 观察窗到点，读超时是收窗信号
			}
			return nil, err
		}
		ntp, rtp, ok := proxySRParse(f.Data)
		if !ok || f.Channel != channels[0]+1 {
			continue
		}
		want := int64(anchorNTP) - int64(anchorRTP)*1000/90_000
		got := int64(ntp) - int64(rtp)*1000/90_000
		diff, seen = got-want, true
		t.Logf("下游 SR 锚点差值 %dms（want %d got %d）", diff, want, got)
	}
	if !seen {
		return nil, errors.New("观察窗内没有收到下游发送报告")
	}
	return map[string]any{"diff_within_1s": diff >= -proxySRToleranceMS && diff <= proxySRToleranceMS}, nil
}

// TestRTSPProxyFirstPacket 核对拉流代理的起播首包规则：观众在流的中途接入时，
// 收到的第一个 RTP 包应当是视频轨道的包（直通模式从视频关键帧起点回放，转封装模式等视频关键帧起播）。
// 两种模式各对官方版录金样，再对 Go 版跑同一断言。
func TestRTSPProxyFirstPacket(t *testing.T) {
	for _, pc := range proxyDirectCases() {
		t.Run(pc.name, func(t *testing.T) {
			c := harness.NewCase(t, harness.CaseOptions{
				NeedsLocal: true, Name: "TestRTSPProxyFirstPacket_" + pc.name,
				Mutates: "同一台服务既当上游又当代理，观众中途接入观察首包", Start: harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
					{Section: "protocol", Key: "add_mute_audio", Value: "0"},
					{Section: "protocol", Key: "modify_stamp", Value: "0"},
					{Section: "rtsp", Key: "directProxy", Value: pc.direct},
				}},
			})
			c.Doc("首包轨道", func(srv harness.Server) (any, error) {
				return proxyFirstPacketObserve(t, srv, pc)
			})
		})
	}
}

// proxyFirstPacketObserve 按用例配置等第一个完整 GOP 进环后接入观众，返回收到的第一个 RTP 包属于哪条轨道。
func proxyFirstPacketObserve(t *testing.T, srv harness.Server, pc proxyDirectCase) (any, error) {
	_, _, cleanup := proxySRSetup(t, srv, pc)
	defer cleanup()
	// 等第一个完整 GOP（关键帧加后续帧）进环再接入：官方版转封装模式在「轨道已就绪、
	// 环里还没有关键帧」的窗口接入会先收到音频包，属起播前的竞态窗口，不是起播规则本身。
	shellWaitFor(t, "首个完整 GOP 进环", func() bool {
		m := shellAPI(t, srv, "getMediaInfo", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", "relay")
		tracks, ok := m["tracks"].([]any)
		if !ok {
			return false
		}
		frames, ok := lossTrack(tracks, 0)["frames"].(float64)
		return ok && frames >= 6
	})
	p, channels := proxySRViewer(t, srv)
	defer func() {
		_ = p.Close() // 尽力清理：用例结束后的连接收尾
	}()
	for {
		f, err := proxySRReadFrame(p, proxyFirstPacketTimeout)
		if err != nil {
			return nil, err
		}
		if f.Channel%2 != 0 {
			continue // RTCP 报告不算起播首包
		}
		if f.Channel == channels[0] {
			return "video", nil
		}
		return "audio", nil
	}
}
