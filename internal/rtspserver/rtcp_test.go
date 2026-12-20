package rtspserver

import (
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// TestReportFeedback 从接收端回送真实 RR，确认报告中的错误 SSRC 不会污染另一条轨道。
func TestReportFeedback(t *testing.T) {
	now := time.UnixMilli(1700000000500)
	clock := func() time.Time { return now }
	tr := &transport{}
	r := &tr.reports
	r.send = rtp.NewSendContext(clock)
	r.ssrc = 7
	r.send.OnRTP(160, uint64(now.UnixMilli()), 172)
	sr := rtp.ParseRTCP(r.send.CreateSR(7))[0]
	recv := rtp.NewRecvContext(clock)
	recv.OnRTCP(sr)
	wrong := recv.CreateRR(10, 9)
	right := recv.CreateRR(10, 7)
	now = now.Add(80 * time.Millisecond)
	if tr.feedback(wrong[:7]) || tr.feedback(wrong) || r.send.RTT(9) != 0 {
		t.Fatal("错误的反馈不能刷新保活或改变时延")
	}
	if !tr.feedback(right) || r.send.RTT(7) != 80 {
		t.Fatalf("往返时延 %d", r.send.RTT(7))
	}
}

// TestReportClock 确认发布端的 SR 校准后续媒体时间，其他源和截断报告不能更改这个基准。
func TestReportClock(t *testing.T) {
	tr := &transport{rec: &receiver{input: rtp.NewTrack(rtp.DefaultMaxSizeKB, nil)}}
	tr.reports.recv = rtp.NewRecvContext(nil)
	tr.reports.ssrc = 7
	sender := rtp.NewSendContext(nil)
	sender.OnRTP(160, 1700000000500, 172)
	if !tr.feedback(sender.CreateSR(7)) {
		t.Fatal("未接受发布源的 SR")
	}
	sender.OnRTP(160, 1700000001500, 172)
	if tr.feedback(sender.CreateSR(9)) || tr.feedback(sender.CreateSR(7)[:8]) {
		t.Fatal("误接受其他源或残缺的 SR")
	}
	p, err := tr.rec.input.Input(media.TrackAudio, 8000, []byte{0x80, 8, 0, 2, 0, 0, 1, 64, 0, 0, 0, 7, 0})
	if err != nil || p == nil || p.NtpStamp != 1700000000520 {
		t.Fatalf("后续 RTP 时间错误 %+v %v", p, err)
	}
}
