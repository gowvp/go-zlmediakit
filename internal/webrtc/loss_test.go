package webrtc

import (
	"encoding/binary"
	"sync"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// lossPacket 拼一个带 4 字节交织前缀的 RTP 包，只填统计会读到的序号和 SSRC。
func lossPacket(seq uint16, ssrc uint32) *rtp.Packet {
	data := make([]byte, 4+12+4)
	data[4] = 0x80
	binary.BigEndian.PutUint16(data[6:], seq)
	binary.BigEndian.PutUint32(data[12:], ssrc)
	return &rtp.Packet{Data: data, SampleRate: 90000}
}

// TestLossStatsInterval 区间丢包率：第一次读出整数百分比并开始新区间，紧接着再读回 -1。
func TestLossStatsInterval(t *testing.T) {
	t.Parallel()
	l := newLossStats()
	if got := l.rate(media.TrackVideo); got != -1 {
		t.Fatalf("没有数据时应为 -1，实际 %v", got)
	}
	for seq := uint16(1); seq <= 10; seq++ {
		if seq == 4 || seq == 5 {
			continue
		}
		l.onPacket(media.TrackVideo, lossPacket(seq, 7))
	}
	if got := l.rate(media.TrackVideo); got != 20 {
		t.Fatalf("丢 2 个、应收 10 个应为 20，实际 %v", got)
	}
	if got := l.rate(media.TrackVideo); got != -1 {
		t.Fatalf("区间内没有新包应为 -1，实际 %v", got)
	}
	if got := l.rate(media.TrackAudio); got != -1 {
		t.Fatalf("没有音频数据应为 -1，实际 %v", got)
	}
}

// TestLossStatsIntegerPercent 官方先用整数算百分比：6 个缺口、63 个应收得到 9，而不是 9.52。
func TestLossStatsIntegerPercent(t *testing.T) {
	t.Parallel()
	l := newLossStats()
	for seq := uint16(1); seq <= 63; seq++ {
		if seq >= 10 && seq <= 15 {
			continue
		}
		l.onPacket(media.TrackVideo, lossPacket(seq, 7))
	}
	if got := l.rate(media.TrackVideo); got != 9 {
		t.Fatalf("实际 %v", got)
	}
}

// TestLossStatsFirstSSRCOnly 同一类轨道只统计第一个 SSRC，另一个 SSRC 的包（simulcast 的其他层）不混进来。
func TestLossStatsFirstSSRCOnly(t *testing.T) {
	t.Parallel()
	l := newLossStats()
	l.onPacket(media.TrackVideo, lossPacket(1, 7))
	l.onPacket(media.TrackVideo, lossPacket(500, 8))
	l.onPacket(media.TrackVideo, lossPacket(2, 7))
	if got := l.rate(media.TrackVideo); got != 0 {
		t.Fatalf("只有 SSRC 7 的两个连续包，丢包率应为 0，实际 %v", got)
	}
}

// TestLossStatsNil 没有统计对象（主动 WHEP 之外的来源）时读写都安全，读回 -1。
func TestLossStatsNil(t *testing.T) {
	t.Parallel()
	var l *lossStats
	l.onPacket(media.TrackVideo, lossPacket(1, 1))
	if got := l.rate(media.TrackVideo); got != -1 {
		t.Fatalf("实际 %v", got)
	}
}

// TestLossStatsConcurrent 读取协程写入、接口协程读取同时发生，由 -race 检查数据竞争。
func TestLossStatsConcurrent(t *testing.T) {
	t.Parallel()
	l := newLossStats()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for seq := uint16(1); seq < 2000; seq++ {
			l.onPacket(media.TrackVideo, lossPacket(seq, 1))
		}
	}()
	go func() {
		defer wg.Done()
		for range 2000 {
			l.rate(media.TrackVideo)
		}
	}()
	wg.Wait()
}

// TestLossStatsRegistRate 首次 RTSP 注册通知的丢包率是 100（官方在第一个包入统计之前发通知），
// 并把区间起点定在「应收 1、丢 1」：之后的区间只算起点之后的包，没有对应统计时返回 -1。
func TestLossStatsRegistRate(t *testing.T) {
	t.Parallel()
	var nilStats *lossStats
	if nilStats.registRate(media.TrackVideo, media.SchemaRTSP, media.SchemaRTSP, media.SchemaRTMP) != -1 {
		t.Fatal("空统计表应为 -1")
	}
	l := newLossStats()
	if got := l.registRate(media.TrackVideo, media.SchemaRTSP, media.SchemaRTSP, media.SchemaRTMP); got != -1 {
		t.Fatalf("还没有收到包应为 -1，实际 %v", got)
	}
	for seq := uint16(1); seq <= 63; seq++ {
		if seq >= 10 && seq <= 15 {
			continue
		}
		l.onPacket(media.TrackVideo, lossPacket(seq, 7))
	}
	if got := l.registRate(media.TrackVideo, media.SchemaRTSP, media.SchemaRTSP, media.SchemaRTMP); got != 100 {
		t.Fatalf("注册通知应为 100，实际 %v", got)
	}
	// 区间从应收 1、丢 1 起算：应收 62 个、丢 5 个，5*100/62 取整是 8。
	if got := l.rate(media.TrackVideo); got != 8 {
		t.Fatalf("注册之后的区间丢包率应为 8，实际 %v", got)
	}
	if got := l.registRate(media.TrackAudio, media.SchemaRTSP, media.SchemaRTSP, media.SchemaRTMP); got != -1 {
		t.Fatalf("没有音频统计应为 -1，实际 %v", got)
	}
}

// TestLossStatsRegistrationOrder 故意让异步通知倒序到达，确认延迟的 RTSP 通知不会覆盖首帧区间起点。
func TestLossStatsRegistrationOrder(t *testing.T) {
	t.Parallel()
	l := newLossStats()
	for _, seq := range []uint16{1, 2, 3, 4, 6, 7} {
		pkt := lossPacket(seq, 7)
		if seq >= 3 {
			pkt.Data[5] |= 0x80
		}
		l.onPacket(media.TrackVideo, pkt)
	}
	for _, tc := range []struct {
		schema string
		want   float32
	}{{media.SchemaTS, -1}, {media.SchemaRTMP, 0}, {media.SchemaFMP4, -1}, {media.SchemaRTSP, 100}} {
		if got := l.registRate(media.TrackVideo, tc.schema, media.SchemaRTSP, media.SchemaRTMP); got != tc.want {
			t.Fatalf("%s 注册时应为 %v，实际 %v", tc.schema, tc.want, got)
		}
	}
	if got := l.rate(media.TrackVideo); got != 25 {
		t.Fatalf("首帧后 4 个包缺 1 个，应为 25，实际 %v", got)
	}
	if got := l.registRate(media.TrackVideo, media.SchemaRTSP, media.SchemaRTSP, media.SchemaRTMP); got != -1 {
		t.Fatalf("重复注册不能重置统计，实际 %v", got)
	}
}

// TestLossStatsEarlyTS 在 SPS 和 PPS 到达后立即发 TS 通知，查询仍从首帧结束起算，不能提前消费帧内包。
func TestLossStatsEarlyTS(t *testing.T) {
	t.Parallel()
	l := newLossStats()
	for _, seq := range []uint16{1, 2, 3, 4, 6, 7} {
		pkt := lossPacket(seq, 7)
		if seq >= 3 {
			pkt.Data[5] |= 0x80
		}
		l.onPacket(media.TrackVideo, pkt)
		if seq == 2 && l.registRate(media.TrackVideo, media.SchemaTS, "", media.SchemaTS) != 0 {
			t.Fatal("收到的两个参数包没有缺口")
		}
	}
	if got := l.rate(media.TrackVideo); got != 25 {
		t.Fatalf("首帧后 4 个包缺 1 个，应为 25，实际 %v", got)
	}
}
