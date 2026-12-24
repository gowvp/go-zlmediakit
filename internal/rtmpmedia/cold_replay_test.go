package rtmpmedia

import (
	"bytes"
	"encoding/hex"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"testing"
	"time"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// TestRTSPColdRTMPReplay 原码 GOP 在没有 RTMP 读者时已经保存在源帧环，
// 首位和第二位观众应从同一个真实 IDR 开始，而不是等待下一关键帧。
func TestRTSPColdRTMPReplay(t *testing.T) {
	reg, m := newColdReplaySource(t)
	defer m.Close()
	for _, dts := range []uint64{0, 1000} {
		feedColdFrame(t, m, dts, true)
		feedColdFrame(t, m, dts+40, false)
		feedColdFrame(t, m, dts+80, false)
	}
	s := reg.lookup(streamKey(testInfo("cold-replay")))
	if s == nil {
		t.Fatal("冷媒体源应已登记")
	}
	first := subscribeColdRTMP(t, s)
	defer first.Close()
	second := subscribeColdRTMP(t, s)
	defer second.Close()
	for _, sub := range []rtmp.Subscription{first, second} {
		checkReplayIDR(t, sub, 1000)
	}
	feedColdFrame(t, m, 1120, false)
	for _, sub := range []rtmp.Subscription{first, second} {
		checkReplayLive(t, sub, 1080)
	}
	first.Close()
	second.Close()
	feedColdFrame(t, m, 2000, true)
	feedColdFrame(t, m, 2040, false)
	feedColdFrame(t, m, 2080, false)
	again := subscribeColdRTMP(t, s)
	defer again.Close()
	checkReplayIDR(t, again, 2000)
}

// newColdReplaySource 建立实际走 Muxer FrameRef 缓存与按需 RTMP 输出的直播源。
func newColdReplaySource(t *testing.T) (*Registry, *media.Muxer) {
	t.Helper()
	reg, registry := newMediaRegistry(testConfig())
	if registry == nil {
		t.Fatal("媒体源注册表缺失")
	}
	info := testInfo("cold-replay")
	opt := media.ProtocolOption{EnableRTMP: true, RTMPDemand: true, MaxTrack: 1}
	m := media.NewMuxer(info.MediaTuple, opt, map[media.OutputKind]media.OutputFactory{media.OutputRTMP: reg.RTCOutput}, media.MuxerConfig{GopCache: 1, Sink: media.SinkConfig{UnreadyFrameCache: 100}}, media.MuxerEvents{})
	m.SetOrigin(fakeOrigin{typ: media.OriginRTSPPush})
	sps, err := hex.DecodeString("6742c00ad9047b011000000300100000030320f1226480")
	if err != nil {
		t.Fatal(err)
	}
	pps, err := hex.DecodeString("68cb83cb20")
	if err != nil {
		t.Fatal(err)
	}
	if !m.Sink().AddTrack(media.NewH264Track(sps, pps, nil)) {
		t.Fatal("无法登记视频轨道")
	}
	return reg, m
}

// feedColdFrame 使用项目的真实 H264 金样 NAL，经过普通输入及轨道配置注入流程。
func feedColdFrame(t *testing.T, m *media.Muxer, dts uint64, key bool) {
	t.Helper()
	payload := w.H264Inter()[9:]
	if key {
		payload = w.H264Key()[9:]
	}
	ok, err := m.Sink().InputFrame(media.Frame{Codec: media.CodecH264, DTS: dts, PTS: dts, Data: payload})
	if err != nil || !ok {
		t.Fatalf("输入失败 %v %v", ok, err)
	}
}

// checkReplayIDR 确认首个历史视频包具有真实 IDR 载荷、原时间戳及完整重放。
func checkReplayIDR(t *testing.T, sub rtmp.Subscription, want uint32) {
	t.Helper()
	if sub.ReplayLen() < 2 {
		t.Fatal("冷首订阅未原子重放历史 GOP")
	}
	p := (<-sub.C()).Data
	if !p.IsVideoKeyFrame() || p.Timestamp != want || !bytes.Contains(p.PayloadBytes(), w.H264Key()[9:]) {
		t.Fatalf("历史首帧错误 timestamp=%d payload=%x", p.Timestamp, p.PayloadBytes())
	}
	// 历史中已经完整的后续 P 帧也必须保留。
	p = (<-sub.C()).Data
	if p.Timestamp != want+40 || !bytes.Contains(p.PayloadBytes(), w.H264Inter()[9:]) {
		t.Fatalf("历史 P 帧错误 timestamp=%d payload=%x", p.Timestamp, p.PayloadBytes())
	}
}

// checkReplayLive 确认尾部尚未完成的 AU 由下一实时输入自然刷出。
func checkReplayLive(t *testing.T, sub rtmp.Subscription, want uint32) {
	t.Helper()
	select {
	case item := <-sub.C():
		if item.Data.Timestamp != want || !bytes.Contains(item.Data.PayloadBytes(), w.H264Inter()[9:]) {
			t.Fatalf("重放与实时不连续: %v", item.Data)
		}
	default:
		t.Fatal("没有收到衔接实时帧")
	}
}

// TestRTSPColdReplayConcurrent 多个首观众共享一次重放，父帧环不因重放增加数据。
func TestRTSPColdReplayConcurrent(t *testing.T) {
	reg, m := newColdReplaySource(t)
	defer m.Close()
	feedColdFrame(t, m, 0, true)
	feedColdFrame(t, m, 40, false)
	feedColdFrame(t, m, 80, false)
	s := reg.lookup(streamKey(testInfo("cold-replay")))
	parent := m.Subscribe(ring.SubOptions{NoCache: true})
	defer parent.Close()
	ch := make(chan rtmp.Subscription, 2)
	for range 2 {
		go func() {
			snap, ok := s.PreparePlayback()
			if !ok {
				t.Errorf("原子订阅不可用")
			}
			ch <- snap.Sub
		}()
	}
	a, b := <-ch, <-ch
	defer a.Close()
	defer b.Close()
	if a.ReplayLen() < 2 || b.ReplayLen() != a.ReplayLen() {
		t.Fatalf("不完整历史: %d / %d", a.ReplayLen(), b.ReplayLen())
	}
	for range a.ReplayLen() {
		if (<-a.C()).Data != (<-b.C()).Data {
			t.Fatal("两个首观众收到不同封包，发生了重复转封装")
		}
	}
	if len(parent.C()) != 0 {
		t.Fatal("冷重放不得向父帧环和其他输出重新分发")
	}
}

// TestRTSPColdReplayBrokenOrOversize 缺包或已有 GOP 超上限时禁止重放不完整片段。
func TestRTSPColdReplayBrokenOrOversize(t *testing.T) {
	for _, oversized := range []bool{false, true} {
		t.Run(map[bool]string{false: "broken", true: "oversize"}[oversized], func(t *testing.T) {
			reg, m := newColdReplaySource(t)
			defer m.Close()
			feedColdFrame(t, m, 0, true)
			feedColdFrame(t, m, 40, false)
			feedColdFrame(t, m, 80, false)
			if oversized {
				for i := range 1100 {
					feedColdFrame(t, m, uint64(120+i*40), false)
				}
			} else {
				m.InvalidateFrameHistory()
			}
			s := reg.lookup(streamKey(testInfo("cold-replay")))
			sub := subscribeColdRTMP(t, s)
			defer sub.Close()
			if sub.ReplayLen() != 0 {
				t.Fatal("不完整 GOP 被重放")
			}
		})
	}
}

// TestRTSPColdReplayAAC 核对双轨真实 H264/AAC 历史编码载荷及时间戳。
// 允许超长：完整保留双轨输入、首订阅及比对的同一验证场景。
func TestRTSPColdReplayAAC(t *testing.T) {
	reg, registry := newMediaRegistry(testConfig())
	if registry == nil {
		t.Fatal("媒体源注册表缺失")
	}
	info := testInfo("audio-history")
	opt := media.ProtocolOption{EnableRTMP: true, EnableAudio: true, RTMPDemand: true, MaxTrack: 2}
	m := media.NewMuxer(info.MediaTuple, opt, map[media.OutputKind]media.OutputFactory{media.OutputRTMP: reg.RTCOutput}, media.MuxerConfig{GopCache: 1, Sink: media.SinkConfig{WaitTrackReady: time.Second, WaitAddTrack: time.Second, WaitAudioData: time.Second, UnreadyFrameCache: 100}}, media.MuxerEvents{})
	defer m.Close()
	m.SetOrigin(fakeOrigin{typ: media.OriginRTSPPush})
	sps, err := hex.DecodeString("6742c00ad9047b011000000300100000030320f1226480")
	if err != nil {
		t.Fatal(err)
	}
	pps, err := hex.DecodeString("68cb83cb20")
	if err != nil {
		t.Fatal(err)
	}
	a, err := media.NewAACTrack(w.AACConfig()[2:], nil)
	if err != nil {
		t.Fatal(err)
	}
	if !m.Sink().AddTrack(media.NewH264Track(sps, pps, nil)) || !m.Sink().AddTrack(a) {
		t.Fatal("轨道创建失败")
	}
	for _, dts := range []uint64{0, 1000} {
		feedColdFrame(t, m, dts, true)
		if ok, err := m.Sink().InputFrame(media.Frame{Codec: media.CodecAAC, DTS: dts + 10, Data: w.AACFrame()[2:]}); err != nil || !ok {
			t.Fatalf("音频输入失败 %v", err)
		}
		feedColdFrame(t, m, dts+40, false)
		feedColdFrame(t, m, dts+80, false)
	}
	s := reg.lookup(streamKey(info))
	snapshot, prepared := s.PreparePlayback()
	if !prepared || len(snapshot.Config) != 2 || !snapshot.HasMetadata {
		t.Fatal("没有在同一订阅切点准备音视频配置")
	}
	sub := snapshot.Sub
	defer sub.Close()
	var key, audio bool
	for range sub.ReplayLen() {
		p := (<-sub.C()).Data
		key = key || p.Type == rtmp.TypeVideo && p.Timestamp == 1000 && bytes.Contains(p.PayloadBytes(), w.H264Key()[9:])
		audio = audio || p.Type == rtmp.TypeAudio && p.Timestamp == 1010 && bytes.Equal(p.PayloadBytes()[2:], w.AACFrame()[2:])
	}
	if !key || !audio {
		t.Fatalf("双轨历史不完整 key=%t audio=%t", key, audio)
	}
}

// TestRTSPColdReplayHEVC 验证 H265 真 IDR 和全部参数集也能通过同一历史策略。
func TestRTSPColdReplayHEVC(t *testing.T) {
	reg, registry := newMediaRegistry(testConfig())
	if registry == nil {
		t.Fatal("媒体源注册表缺失")
	}
	info := testInfo("hevc-history")
	opt := media.ProtocolOption{EnableRTMP: true, RTMPDemand: true, MaxTrack: 1}
	m := media.NewMuxer(info.MediaTuple, opt, map[media.OutputKind]media.OutputFactory{media.OutputRTMP: reg.RTCOutput}, media.MuxerConfig{GopCache: 1, Sink: media.SinkConfig{UnreadyFrameCache: 100}}, media.MuxerEvents{})
	defer m.Close()
	m.SetOrigin(fakeOrigin{typ: media.OriginRTSPPush})
	if !m.Sink().AddTrack(media.NewH265Track(w.H265VPS(), w.H265SPS(), w.H265PPS(), nil)) {
		t.Fatal("H265轨道登记失败")
	}
	for _, dts := range []uint64{0, 1000} {
		for i, nal := range [][]byte{w.H265IDR(), w.H265P(), w.H265P()} {
			stamp := dts + uint64(i*40)
			if ok, err := m.Sink().InputFrame(media.Frame{Codec: media.CodecH265, Data: nal, DTS: stamp, PTS: stamp}); !ok || err != nil {
				t.Fatalf("H265输入失败 %v", err)
			}
		}
	}
	s := reg.lookup(streamKey(info))
	if s == nil {
		t.Fatal("H265源未登记")
	}
	sub := subscribeColdRTMP(t, s)
	defer sub.Close()
	if sub.ReplayLen() == 0 {
		t.Fatal("H265未重放历史")
	}
	p := (<-sub.C()).Data
	if !p.IsVideoKeyFrame() || p.Timestamp != 1000 || !bytes.Contains(p.PayloadBytes(), w.H265IDR()) {
		t.Fatalf("H265历史错误 timestamp=%d", p.Timestamp)
	}
}

// TestRTSPColdReplayConfigChange 只有真正完整随机访问点并且参数一致时才有冷重放。
func TestRTSPColdReplayConfigChange(t *testing.T) {
	reg, m := newColdReplaySource(t)
	defer m.Close()
	feedColdFrame(t, m, 0, true)
	feedColdFrame(t, m, 40, false)
	feedColdFrame(t, m, 80, false)
	// 在还没有新的 IDR 前输入配置帧，不能把配置伪关键当作合法 GOP。
	ok, err := m.Sink().InputFrame(media.Frame{Codec: media.CodecH264, DTS: 1000, PTS: 1000, Data: []byte{0x67, 0x42, 0xc0, 0x0a, 0xd9, 0x04, 0x7b, 0x01}})
	if err != nil || !ok {
		t.Fatalf("配置输入失败 %v", err)
	}
	s := reg.lookup(streamKey(testInfo("cold-replay")))
	sub := subscribeColdRTMP(t, s)
	defer sub.Close()
	if sub.ReplayLen() != 0 {
		t.Fatal("配置变化后的不完整 GOP 被重放")
	}
}

// TestRTSPColdReplayReset 新推流轨道重置必须关闭旧订阅并仅回放当前 epoch。
func TestRTSPColdReplayReset(t *testing.T) {
	reg, m := newColdReplaySource(t)
	defer m.Close()
	feedColdFrame(t, m, 0, true)
	feedColdFrame(t, m, 40, false)
	feedColdFrame(t, m, 80, false)
	old := reg.lookup(streamKey(testInfo("cold-replay")))
	sub := subscribeColdRTMP(t, old)
	defer sub.Close()
	m.ResetTracks()
	if sub.Err() == nil {
		t.Fatal("重置后旧订阅未关闭")
	}
	sps, err := hex.DecodeString("6742c00ad9047b011000000300100000030320f1226480")
	if err != nil {
		t.Fatal(err)
	}
	pps, err := hex.DecodeString("68cb83cb20")
	if err != nil {
		t.Fatal(err)
	}
	if !m.Sink().AddTrack(media.NewH264Track(sps, pps, nil)) {
		t.Fatal("新轨道登记失败")
	}
	feedColdFrame(t, m, 2000, true)
	feedColdFrame(t, m, 2040, false)
	feedColdFrame(t, m, 2080, false)
	s := reg.lookup(streamKey(testInfo("cold-replay")))
	if s == nil || s == old {
		t.Fatal("旧 epoch 未清理")
	}
	again := subscribeColdRTMP(t, s)
	defer again.Close()
	checkReplayIDR(t, again, 2000)
}

// TestRTSPColdReplayByteBudget 异常大 GOP 不额外物化派生历史或阻塞同步订阅。
func TestRTSPColdReplayByteBudget(t *testing.T) {
	reg, m := newColdReplaySource(t)
	defer m.Close()
	feedColdFrame(t, m, 0, true)
	feedColdFrame(t, m, 40, false)
	big := make([]byte, maxColdReplayBytes+1)
	copy(big, w.H264Inter()[9:])
	if ok, err := m.Sink().InputFrame(media.Frame{Codec: media.CodecH264, DTS: 80, PTS: 80, Data: big}); !ok || err != nil {
		t.Fatalf("大帧输入失败 %v", err)
	}
	s := reg.lookup(streamKey(testInfo("cold-replay")))
	sub := subscribeColdRTMP(t, s)
	defer sub.Close()
	if sub.ReplayLen() != 0 {
		t.Fatal("超出冷重放字节预算的历史仍被转换")
	}
}

// TestRTSPColdReplayCloseConcurrent 首订阅与源关闭并发时不泄漏订阅或卡住锁。
func TestRTSPColdReplayCloseConcurrent(t *testing.T) {
	reg, m := newColdReplaySource(t)
	feedColdFrame(t, m, 0, true)
	feedColdFrame(t, m, 40, false)
	feedColdFrame(t, m, 80, false)
	s := reg.lookup(streamKey(testInfo("cold-replay")))
	ch := make(chan rtmp.Subscription, 1)
	done := make(chan struct{})
	go func() {
		snap, ok := s.PreparePlayback()
		if !ok {
			t.Errorf("原子订阅不可用")
		}
		ch <- snap.Sub
	}()
	go func() { m.Close(); close(done) }()
	select {
	case sub := <-ch:
		defer sub.Close()
		select {
		case <-done:
			if sub.Err() == nil {
				t.Fatal("源关闭后订阅仍打开")
			}
		case <-time.After(testWait):
			t.Fatal("关闭卡住")
		}
	case <-time.After(testWait):
		t.Fatal("订阅卡住")
	}
}

// subscribeColdRTMP 使用原生 RTMP 会话的原子编码头及订阅入口。
func subscribeColdRTMP(t *testing.T, s *Stream) rtmp.Subscription {
	t.Helper()
	snap, ok := s.PreparePlayback()
	if !ok || snap.Sub == nil {
		t.Fatal("原生 RTMP 的原子订阅不可用")
	}
	return snap.Sub
}

// TestRTSPColdReplayLegacySubscribe 不支持原子头快照的旧消费者保持原来的冷启动方式。
func TestRTSPColdReplayLegacySubscribe(t *testing.T) {
	reg, m := newColdReplaySource(t)
	defer m.Close()
	feedColdFrame(t, m, 0, true)
	feedColdFrame(t, m, 40, false)
	feedColdFrame(t, m, 80, false)
	s := reg.lookup(streamKey(testInfo("cold-replay")))
	legacy := s.Subscribe()
	defer legacy.Close()
	if legacy.ReplayLen() != 0 {
		t.Fatal("旧消费者不应隐式启用历史重放")
	}
	feedColdFrame(t, m, 1000, true)
	feedColdFrame(t, m, 1040, false)
	select {
	case it := <-legacy.C():
		if it.Data.Timestamp != 1000 || !it.Data.IsVideoKeyFrame() {
			t.Fatal("旧消费者实时首 IDR 异常")
		}
	default:
		t.Fatal("旧消费者未继续接收实时 IDR")
	}
}
