package rtp

import (
	"encoding/binary"
	"reflect"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// rtpPacket 构造一个最小的 RTP 报文（版本 2，指定 pt、序号、时间戳、SSRC，带 n 字节负载）。
func rtpPacket(pt uint8, seq uint16, stamp, ssrc uint32, n int) []byte {
	b := make([]byte, 12+n)
	b[0], b[1] = 0x80, pt
	binary.BigEndian.PutUint16(b[2:], seq)
	binary.BigEndian.PutUint32(b[4:], stamp)
	binary.BigEndian.PutUint32(b[8:], ssrc)
	return b
}

// accept 喂一个报文给轨道，期望没有错误，返回被接受的包（被忽略时为 nil）。
func accept(t *testing.T, tr *Track, data []byte) *Packet {
	t.Helper()
	p, err := tr.Input(media.TrackVideo, 90000, data)
	if err != nil {
		t.Fatalf("不应报错：%v", err)
	}
	return p
}

// TestSendContextCreateSR SR 里带上了累计的包数、字节数、最后的 RTP 时间戳和 NTP 时间。
func TestSendContextCreateSR(t *testing.T) {
	s := NewSendContext(newFake().now)
	s.OnRTP(9000, 1700000000123, 100)
	s.OnRTP(12000, 1700000000223, 50)
	ps := ParseRTCP(s.CreateSR(0x1234))
	if len(ps) != 1 || ps[0].PT != RTCPTypeSR {
		t.Fatalf("应生成一个 SR：%+v", ps)
	}
	p := ps[0]
	if p.SSRC != 0x1234 || p.RTPStamp != 12000 || p.PacketCount != 2 || p.OctetCount != 150 {
		t.Fatalf("SR 内容不对：%+v", p)
	}
	if s.Packets() != 2 || s.Bytes() != 150 || s.LastRTPStamp() != 12000 || s.LastNtpStampMS() != 1700000000223 {
		t.Fatal("计数器不对")
	}
	wantSec := uint32(1700000000 + 2208988800)
	if p.NtpMSW != wantSec {
		t.Fatalf("NTP 秒应为 %d，得到 %d", wantSec, p.NtpMSW)
	}
}

// TestSendContextRTT 收到引用了我们发出的 SR 的 RR 后，往返时延 = 现在 - 发 SR 时刻 - 对端延迟。
func TestSendContextRTT(t *testing.T) {
	clk := newFake()
	s := NewSendContext(clk.now)
	s.OnRTP(1, 1700000000500, 10)
	sr := ParseRTCP(s.CreateSR(1))[0]
	lsr := lsrOf(sr.NtpMSW, sr.NtpLSW)
	clk.advance(300 * time.Millisecond)
	rr := &RTCPPacket{PT: RTCPTypeRR, Items: []ReportItem{{SSRC: 77, LastSR: lsr, DelaySinceLastSR: 65536 / 10}}}
	s.OnRTCP(rr)
	if got := s.RTT(77); got < 199 || got > 201 {
		t.Fatalf("RTT 应约 200ms：%d", got)
	}
	// 没有 LSR、LSR 对不上、延迟比间隔还大（结果为负）都不更新。
	s.OnRTCP(&RTCPPacket{PT: RTCPTypeRR, Items: []ReportItem{
		{SSRC: 78}, {SSRC: 79, LastSR: 1}, {SSRC: 80, LastSR: lsr, DelaySinceLastSR: 65536 * 10},
	}})
	for _, ssrc := range []uint32{78, 79, 80} {
		if s.RTT(ssrc) != 0 {
			t.Fatalf("SSRC %d 不应有 RTT", ssrc)
		}
	}
}

// TestSendContextSRMapLimit 记录的 SR 最多保留 4 个，满了删最小的 LSR，和官方一致。
func TestSendContextSRMapLimit(t *testing.T) {
	s := NewSendContext(newFake().now)
	for i := range 10 {
		s.OnRTP(uint32(i), uint64(1700000000000+i*1000), 1)
		s.CreateSR(1)
	}
	if len(s.sentSR) > 4 {
		t.Fatalf("最多保留 4 个：%d", len(s.sentSR))
	}
}

// TestSendContextDLRR 先收到 RRTR 再生成 DLRR：lrr 回填对端 NTP 中间 32 位，dlrr 是等待时长；没收到过则为 0。
func TestSendContextDLRR(t *testing.T) {
	clk := newFake()
	s := NewSendContext(clk.now)
	s.OnRTCP(&RTCPPacket{PT: RTCPTypeXR, SSRC: 5, XRBlockType: XRBlockRRTR, NtpMSW: 0xAAAA1111, NtpLSW: 0x2222BBBB})
	clk.advance(500 * time.Millisecond)
	p := ParseRTCP(s.CreateXRDLRR(9, 5))
	if len(p) != 1 || len(p[0].DLRR) != 1 {
		t.Fatalf("应有一个 DLRR 项：%+v", p)
	}
	it := p[0].DLRR[0]
	if it.SSRC != 5 || it.LRR != 0x11112222 || it.DLRR != 32768 {
		t.Fatalf("DLRR 内容不对：%+v", it)
	}
	p = ParseRTCP(s.CreateXRDLRR(9, 6))
	if it := p[0].DLRR[0]; it.LRR != 0 || it.DLRR != 0 {
		t.Fatalf("没收到过 RRTR 应为 0：%+v", it)
	}
}

// feed 按序号喂给接收端 RTP，每个包间隔 20ms、时间戳涨 1800（90kHz）。
func feed(r *RecvContext, clk *fakeClock, seqs ...uint16) {
	for i, q := range seqs {
		r.OnRTP(q, uint32(i)*1800, 0, 90000, 100)
		clk.advance(20 * time.Millisecond)
	}
}

// TestRecvContextLoss 缺 2 个包：累计丢包 2，区间丢包 2，RR 的丢包率 = 2*256/10。
func TestRecvContextLoss(t *testing.T) {
	clk := newFake()
	r := NewRecvContext(clk.now)
	feed(r, clk, 100, 101, 102, 105, 106, 107, 108, 109)
	if r.Expected() != 10 || r.Lost() != 2 {
		t.Fatalf("expected=%d lost=%d", r.Expected(), r.Lost())
	}
	rr := ParseRTCP(r.CreateRR(1, 2))[0]
	it := rr.Items[0]
	if it.SSRC != 2 || it.Cumulative != 2 || it.Fraction != 51 || it.SeqMax != 109 || it.SeqCycles != 0 {
		t.Fatalf("RR 不对：%+v", it)
	}
	if r.LostInterval() != 2 || r.LostInterval() != 0 {
		t.Fatal("区间丢包应只算一次")
	}
	if r.ExpectedInterval() != 10 || r.ExpectedInterval() != 0 {
		t.Fatal("区间应收数应只算一次")
	}
	// 第二个 RR 区间内没有新丢包。
	feed(r, clk, 110, 111)
	if it := ParseRTCP(r.CreateRR(1, 2))[0].Items[0]; it.Fraction != 0 || it.Cumulative != 2 {
		t.Fatalf("第二个区间应无新丢包：%+v", it)
	}
}

// TestRecvContextNoPacketsRR 没收到过 RTP 时 RR 的丢包字段全是 0。
func TestRecvContextNoPacketsRR(t *testing.T) {
	r := NewRecvContext(newFake().now)
	it := ParseRTCP(r.CreateRR(1, 2))[0].Items[0]
	if it.Fraction != 0 || it.Cumulative != 0 || it.SSRC != 2 {
		t.Fatalf("%+v", it)
	}
	if r.Expected() != 1 {
		t.Fatalf("官方公式在没数据时期望数为 1：%d", r.Expected())
	}
}

// TestRecvContextWrap 序号从 65535 回绕到 0 时回环计数加一，期望包数跨过回环继续计算。
func TestRecvContextWrap(t *testing.T) {
	clk := newFake()
	r := NewRecvContext(clk.now)
	feed(r, clk, 65533, 65534, 65535, 0, 1, 2)
	if r.Expected() != 6 && r.Expected() != 6+65536-65536 {
		t.Fatalf("expected=%d", r.Expected())
	}
	it := ParseRTCP(r.CreateRR(1, 2))[0].Items[0]
	if it.SeqCycles != 1 || it.SeqMax != 2 {
		t.Fatalf("回环后 cycles=1、max=2：%+v", it)
	}
}

// TestRecvContextDuplicates 重复包让 packets 超过 expected，累计丢包按 0 处理，不会下溢成巨大的数。
func TestRecvContextDuplicates(t *testing.T) {
	clk := newFake()
	r := NewRecvContext(clk.now)
	feed(r, clk, 10, 11, 11, 11, 12)
	if r.Lost() != 0 || r.LostInterval() != 0 {
		t.Fatalf("重复包不算丢包：lost=%d", r.Lost())
	}
	if it := ParseRTCP(r.CreateRR(1, 2))[0].Items[0]; it.Fraction != 0 {
		t.Fatalf("%+v", it)
	}
}

// TestRecvContextJitter 到达间隔和时间戳间隔不一致时抖动大于 0；完全匀速则为 0。
func TestRecvContextJitter(t *testing.T) {
	clk := newFake()
	r := NewRecvContext(clk.now)
	feed(r, clk, 1, 2, 3, 4)
	if it := ParseRTCP(r.CreateRR(1, 2))[0].Items[0]; it.Jitter != 0 {
		t.Fatalf("匀速不应有抖动：%d", it.Jitter)
	}
	clk.advance(100 * time.Millisecond)
	r.OnRTP(5, 4*1800, 0, 90000, 1)
	if it := ParseRTCP(r.CreateRR(1, 2))[0].Items[0]; it.Jitter == 0 {
		t.Fatal("到达延迟后应有抖动")
	}
}

// TestRecvContextSRDelay 收到 SR 后，RR 里带回 LSR，DLSR 为收到 SR 之后经过的时间（1/65536 秒）。
func TestRecvContextSRDelay(t *testing.T) {
	clk := newFake()
	r := NewRecvContext(clk.now)
	r.OnRTCP(&RTCPPacket{PT: RTCPTypeRR})
	r.OnRTCP(&RTCPPacket{PT: RTCPTypeSR, NtpMSW: 0xAAAA1111, NtpLSW: 0x2222BBBB})
	clk.advance(250 * time.Millisecond)
	it := ParseRTCP(r.CreateRR(1, 2))[0].Items[0]
	if it.LastSR != 0x11112222 || it.DelaySinceLastSR != 16384 {
		t.Fatalf("LSR/DLSR 不对：%x %d", it.LastSR, it.DelaySinceLastSR)
	}
}

// TestLossFraction 丢包率边界：分母为 0 或没有丢包是 0，丢得比应收还多封顶 255。
func TestLossFraction(t *testing.T) {
	for _, c := range []struct {
		lost, exp int64
		want      uint8
	}{{0, 10, 0}, {5, 0, 0}, {-1, 10, 0}, {1, 2, 128}, {10, 10, 255}, {20, 10, 255}, {1, 1 << 40, 0}} {
		if got := lossFraction(c.lost, c.exp); got != c.want {
			t.Errorf("lossFraction(%d,%d)=%d 期望 %d", c.lost, c.exp, got, c.want)
		}
	}
}

// TestTrackSSRCSwitchGuard 同一路里换 SSRC：3 秒内被拒绝，超过 3 秒无数据则切换；Clear 后立即接受新的。
func TestTrackSSRCSwitchGuard(t *testing.T) {
	clk := newFake()
	tr := NewTrack(DefaultMaxSizeKB, clk.now)
	if p, err := tr.Input(media.TrackVideo, 90000, rtpPacket(96, 1, 0, 111, 4)); p == nil || err != nil {
		t.Fatalf("第一个包应被接受：%v", err)
	}
	clk.advance(2 * time.Second)
	if p := accept(t, tr, rtpPacket(96, 2, 0, 222, 4)); p != nil {
		t.Fatal("3 秒内换 SSRC 应被忽略")
	}
	clk.advance(3 * time.Second)
	if p := accept(t, tr, rtpPacket(96, 3, 0, 222, 4)); p == nil || tr.SSRC() != 222 {
		t.Fatal("超过 3 秒应切换到新 SSRC")
	}
	tr.Clear()
	if p := accept(t, tr, rtpPacket(96, 4, 0, 333, 4)); p == nil || tr.SSRC() != 333 {
		t.Fatal("Clear 后应立即接受新 SSRC")
	}
}

// TestTrackRejects 非法或应忽略的报文：过短、版本不对、采样率 0、超大、pt 不符、扩展头越界、负载为负。
func TestTrackRejects(t *testing.T) {
	tr := NewTrack(1, newFake().now)
	tr.SetPayloadType(96)
	if _, err := tr.Input(media.TrackVideo, 90000, make([]byte, 5)); err == nil {
		t.Fatal("短包应报错")
	}
	bad := rtpPacket(96, 1, 0, 1, 4)
	bad[0] = 0x40
	ignored := [][]byte{bad, rtpPacket(97, 1, 0, 1, 4), rtpPacket(96, 1, 0, 1, 2000)}
	for i, d := range ignored {
		if p, err := tr.Input(media.TrackVideo, 90000, d); p != nil || err != nil {
			t.Fatalf("第 %d 个应被忽略：%v", i, err)
		}
	}
	if p, err := tr.Input(media.TrackVideo, 0, rtpPacket(96, 1, 0, 1, 4)); p != nil || err != nil {
		t.Fatal("采样率 0 应被忽略")
	}
	ext := rtpPacket(96, 1, 0, 1, 2)
	ext[0] |= 0x10
	if _, err := tr.Input(media.TrackVideo, 90000, ext); err == nil {
		t.Fatal("扩展头越界应报错")
	}
	pad := rtpPacket(96, 1, 0, 1, 2)
	pad[0] |= 0x20
	pad[len(pad)-1] = 200
	if _, err := tr.Input(media.TrackVideo, 90000, pad); err == nil {
		t.Fatal("填充大于负载应报错")
	}
}

// TestTrackNtpDisabled SetNtpStamp(0,0) 表示对端不提供 NTP，之后直接用 RTP 时间戳换算毫秒。
func TestTrackNtpDisabled(t *testing.T) {
	tr := NewTrack(DefaultMaxSizeKB, newFake().now)
	tr.SetNtpStamp(0, 0)
	p, err := tr.Input(media.TrackVideo, 90000, rtpPacket(96, 1, 180000, 1, 4))
	if err != nil || p == nil || p.NtpStamp != 2000 {
		t.Fatalf("应为 2000ms：%+v %v", p, err)
	}
}

// TestPacketPayload 负载要去掉固定头、CSRC、扩展头和填充；marker 位来自第二个字节的最高位。
func TestPacketPayload(t *testing.T) {
	tr := NewTrack(DefaultMaxSizeKB, newFake().now)
	raw := rtpPacket(96, 7, 1000, 5, 0)
	raw[0] |= 0x02 // 2 个 CSRC
	raw[1] |= 0x80 // marker
	raw = append(raw, make([]byte, 8)...)
	raw = append(raw, 0, 0, 0, 1) // 扩展头：profile 0，长度 1 个字
	raw = append(raw, 9, 9, 9, 9)
	raw[0] |= 0x10
	raw = append(raw, 1, 2, 3, 0xAA, 0xBB)
	raw[0] |= 0x20 // 末尾 2 字节是填充，最后一个字节是填充长度
	raw[len(raw)-1] = 2
	p := accept(t, tr, raw)
	if p == nil {
		t.Fatal("应被接受")
	}
	if got := p.Payload(); !reflect.DeepEqual(got, []byte{1, 2, 3}) {
		t.Fatalf("负载应为 1 2 3：%v", got)
	}
	if !p.Mark() {
		t.Fatal("marker 位应为真")
	}
	empty := accept(t, tr, rtpPacket(96, 8, 1000, 5, 0))
	if empty == nil || empty.Payload() != nil || empty.Mark() {
		t.Fatal("空负载应返回 nil")
	}
}
