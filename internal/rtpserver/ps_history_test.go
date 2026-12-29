package rtpserver

import (
	"encoding/binary"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// TestPSHistoryGuardState 验证解析中不能回放、解析成功后可回放、异常永久禁用。
func TestPSHistoryGuardState(t *testing.T) {
	var p Process
	o := &origin{p: &p}
	if o.SupportsPSColdReplay() || o.CanReplayPSHistory() {
		t.Fatal("未知来源不应回放")
	}
	p.psHistory.begin()
	if !o.SupportsPSColdReplay() || o.CanReplayPSHistory() {
		t.Fatal("解析中仅允许挂接")
	}
	p.psHistory.finish()
	if !o.CanReplayPSHistory() {
		t.Fatal("正常解析后应允许回放")
	}
	p.psHistory.begin()
	if o.CanReplayPSHistory() {
		t.Fatal("解析新数据时不应回放")
	}
	p.psHistory.block()
	p.psHistory.finish()
	p.psHistory.begin()
	p.psHistory.finish()
	if o.SupportsPSColdReplay() || o.CanReplayPSHistory() {
		t.Fatal("异常后不应恢复")
	}
	o.EnablePSColdHistory()
	if p.psHistory.retain.Load() {
		t.Fatal("永久禁用后不能挂接")
	}
	var fresh Process
	fresh.psHistory.begin()
	fresh.psHistory.finish()
	if !(&origin{p: &fresh}).CanReplayPSHistory() {
		t.Fatal("新来源不应继承旧异常")
	}
}

// historyRTP 构造可验证序号、时间戳和 SSRC 的独占 RTP 包。
func historyRTP(seq uint16, stamp, ssrc uint32) *rtp.Packet {
	data := make([]byte, 13)
	data[0], data[1] = 0x80, 96
	binary.BigEndian.PutUint16(data[2:], seq)
	binary.BigEndian.PutUint32(data[4:], stamp)
	binary.BigEndian.PutUint32(data[8:], ssrc)
	return rtp.NewPacket(media.TrackVideo, 90000, data)
}

// TestPSHistoryGuardSequence 验证跨时间戳、同时间戳、序号回绕和 SSRC 切换。
func TestPSHistoryGuardSequence(t *testing.T) {
	for _, tc := range []struct {
		name        string
		first, next *rtp.Packet
		want        bool
	}{
		{"同时间戳连续", historyRTP(5, 1, 1), historyRTP(6, 1, 1), true},
		{"跨时间戳连续", historyRTP(5, 1, 1), historyRTP(6, 2, 1), true},
		{"同时间戳丢包", historyRTP(5, 1, 1), historyRTP(7, 1, 1), false},
		{"跨时间戳丢包", historyRTP(5, 1, 1), historyRTP(7, 2, 1), false},
		{"序号回绕", historyRTP(65535, 1, 1), historyRTP(0, 2, 1), true},
		{"回绕后丢包", historyRTP(0, 1, 1), historyRTP(2, 2, 1), false},
		{"SSRC变化", historyRTP(5, 1, 1), historyRTP(6, 2, 2), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var h psHistoryGuard
			h.observe(tc.first)
			h.begin()
			h.finish()
			h.observe(tc.next)
			h.begin()
			h.finish()
			if got := h.canReplay(); got != tc.want {
				t.Fatalf("允许回放=%v，预期=%v", got, tc.want)
			}
		})
	}
}

// TestProcessPSHistoryCleanAndInvalid 验证实际 PS 路径能建立历史，畸形 RTP 永久关闭回放资格。
func TestProcessPSHistoryCleanAndInvalid(t *testing.T) {
	p := newProcess(newTestEnv(t, &fakeHooks{}, nil), testTuple, TrackAll)
	defer p.Close()
	if err := feed(p, false, psPackets(t, 1, 30)); err != nil {
		t.Fatal(err)
	}
	o := &origin{p: p}
	if !o.CanReplayPSHistory() {
		t.Fatal("正常 PS 输入后无回放资格")
	}
	if err := p.InputRTP(false, testSock, []byte{0x80, 96}); err == nil {
		t.Fatal("预期畸形 RTP 返回错误")
	}
	if o.SupportsPSColdReplay() || o.CanReplayPSHistory() {
		t.Fatal("畸形 RTP 后仍允许历史回放")
	}
}

// TestPSHistoryCorruptAndDemuxError 验证损坏标记和真实解复用错误都永久禁止冷回放。
func TestPSHistoryCorruptAndDemuxError(t *testing.T) {
	var h psHistoryGuard
	d := newPSDecoder(nil, nil, false, &h)
	h.begin()
	d.onPacket(mpegps.Packet{Flags: mpegps.FlagPacketCorrupt, CodecID: 0})
	h.finish()
	if h.supports() {
		t.Fatal("损坏标记没有禁用")
	}
	var malformed psHistoryGuard
	d = newPSDecoder(nil, nil, false, &malformed)
	d.input(make([]byte, 1024*1024))
	if malformed.supports() {
		t.Fatal("超限畸形 PS 数据没有禁用")
	}
}

// TestPSHistoryRetainOnlyAttached 验证仅实际挂接的清洁 PS 按需 RTMP 输出保留冷历史。
func TestPSHistoryRetainOnlyAttached(t *testing.T) {
	p := &Process{muxer: media.NewMuxer(testTuple, media.ProtocolOption{EnableRTMP: true, RTMPDemand: true}, nil, media.MuxerConfig{}, media.MuxerEvents{})}
	defer p.muxer.Close()
	o := &origin{p: p}
	p.psHistory.begin()
	p.psHistory.finish()
	if p.keepPSHistory() {
		t.Fatal("未挂接时不应额外解析")
	}
	o.EnablePSColdHistory()
	if !p.keepPSHistory() {
		t.Fatal("挂接后应保留历史")
	}
	p.psHistory.block()
	if p.keepPSHistory() {
		t.Fatal("异常后恢复原按需行为")
	}
}

// TestProcessPSHistorySecondPayload 验证同一路出现第二个动态 PS RTP 接收轨道时禁用回放。
func TestProcessPSHistorySecondPayload(t *testing.T) {
	p := newProcess(newTestEnv(t, &fakeHooks{}, nil), testTuple, TrackAll)
	defer p.Close()
	pkts := psPackets(t, 1, 30)
	if err := feed(p, false, pkts); err != nil {
		t.Fatal(err)
	}
	o := &origin{p: p}
	if !o.CanReplayPSHistory() {
		t.Fatal("正常 PS 输入后无回放资格")
	}
	p.mu.Lock()
	pt := uint8(96)
	for pt < 128 && (p.gb.receivers[pt] != nil || p.gb.isDirectPayload(pt)) {
		pt++
	}
	p.mu.Unlock()
	if pt >= 128 {
		t.Fatal("缺少可用动态 payload")
	}
	pk := append([]byte(nil), pkts[0]...)
	pk[1] = pk[1]&0x80 | pt
	if err := p.InputRTP(false, testSock, pk); err != nil {
		t.Fatal(err)
	}
	if o.SupportsPSColdReplay() {
		t.Fatal("第二个动态 RTP 轨道没有禁用")
	}
}

// TestProcessPSHistoryUDP 验证非可靠传输仍沿用原历史策略。
func TestProcessPSHistoryUDP(t *testing.T) {
	p := newProcess(newTestEnv(t, &fakeHooks{}, nil), testTuple, TrackAll)
	defer p.Close()
	if err := feed(p, true, psPackets(t, 1, 30)); err != nil {
		t.Fatal(err)
	}
	o := &origin{p: p}
	if o.SupportsPSColdReplay() || o.CanReplayPSHistory() {
		t.Fatal("UDP 不应开启 TCP 专用历史回放")
	}
	if !o.SupportsPSRTSPZeroStamp() {
		t.Fatal("完整UDP PS应提供已确认首时戳资格")
	}
	// An actual invalid RTP datagram invalidates the observed clock,
	// independently of UDP's already-denied replay capability.
	if err := p.InputRTP(true, testSock, []byte{0x80, 96}); err == nil {
		t.Fatal("畸形RTP未拒绝")
	}
	if o.SupportsPSRTSPZeroStamp() || o.SupportsPSColdReplay() {
		t.Fatal("损坏PS不得新增零时戳修正")
	}
}

// TestProcessPSHistoryTCPGap 验证 TCP 真实 PS 输入出现尚未完成排序的缺口时立刻撤销历史资格。
func TestProcessPSHistoryTCPGap(t *testing.T) {
	p := newProcess(newTestEnv(t, &fakeHooks{}, nil), testTuple, TrackAll)
	defer p.Close()
	pkts := psPackets(t, 1, 30)
	cut := len(pkts) - 4
	if err := feed(p, false, pkts[:cut]); err != nil {
		t.Fatal(err)
	}
	o := &origin{p: p}
	if !o.CanReplayPSHistory() {
		t.Fatal("正常 TCP PS 输入后无回放资格")
	}
	if err := p.InputRTP(false, testSock, pkts[cut+1]); err != nil {
		t.Fatal(err)
	}
	if o.SupportsPSColdReplay() || o.CanReplayPSHistory() {
		t.Fatal("缺口尚在排序器等待时仍回放历史")
	}
	if err := p.InputRTP(false, testSock, pkts[cut]); err != nil {
		t.Fatal(err)
	}
	if o.CanReplayPSHistory() {
		t.Fatal("乱序补齐仍不应恢复本次收流的冷回放资格")
	}
}

// TestPSRTSPHistoryMustBeRetained 未持续维护父历史即便PS完整也不能冷回放，避免陈旧GOP。
func TestPSRTSPHistoryMustBeRetained(t *testing.T) {
	m := media.NewMuxer(media.MediaTuple{}, media.ProtocolOption{EnableRTMP: true, RTMPDemand: true}, nil, media.MuxerConfig{}, media.MuxerEvents{})
	defer m.Close()
	var p Process
	o := &origin{p: &p, mux: m}
	p.psHistory.begin()
	p.psHistory.finish()
	if o.CanReplayPSRTSPHistory() {
		t.Fatal("未挂接持续保留错误授权")
	}
	o.EnablePSColdHistory()
	if !o.CanReplayPSRTSPHistory() {
		t.Fatal("已保留的清洁父GOP未授权")
	}
	p.psHistory.begin()
	if o.CanReplayPSRTSPHistory() {
		t.Fatal("解析中仍授权冷重放")
	}
	p.psHistory.block()
	p.psHistory.finish()
	if o.CanReplayPSRTSPHistory() {
		t.Fatal("异常后仍授权")
	}
}
