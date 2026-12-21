package rtsp

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/rtmpmedia"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// lossTrack 创建一条已经收到 seqs 序号的轨道，用来检查累计丢包比例。
func lossTrack(track media.Track, seqs ...uint16) *clientTrack {
	t := &clientTrack{track: track, recv: rtp.NewRecvContext(nil)}
	for _, seq := range seqs {
		t.recv.OnRTP(seq, 0, 0, 90000, 100)
	}
	return t
}

// TestPullerLossRateByType 累计丢包比例按轨道类型取值，不是百分数，反复读取不变。
func TestPullerLossRateByType(t *testing.T) {
	t.Parallel()
	aac, err := media.NewAACTrack(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	video := lossTrack(media.NewH264Track(nil, nil, nil), 1, 2, 3, 6)
	audio := lossTrack(aac, 1, 2, 3, 4)
	p := &Puller{}
	if got := p.LossRate(media.TrackVideo); got != 0 {
		t.Fatalf("还没连上应为 0，实际 %v", got)
	}
	p.receiver.Store(&clientReceiver{order: []*clientTrack{video, audio}})
	for range 2 {
		if got := p.LossRate(media.TrackVideo); got != 2.0/6.0 {
			t.Fatalf("视频应为 2/6，实际 %v", got)
		}
		if got := p.LossRate(media.TrackAudio); got != 0 {
			t.Fatalf("音频应为 0，实际 %v", got)
		}
	}
}

// TestPullerLossRateFallback 没有对应类型：只有一条轨道时用那一条，有多条时把所有轨道加在一起算；没有应收包是 0。
func TestPullerLossRateFallback(t *testing.T) {
	t.Parallel()
	only := &clientReceiver{order: []*clientTrack{lossTrack(media.NewH264Track(nil, nil, nil), 1, 3)}}
	if got := only.lossRate(media.TrackAudio); got != 1.0/3.0 {
		t.Fatalf("单轨应取那一条，实际 %v", got)
	}
	aac, err := media.NewAACTrack(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	both := &clientReceiver{order: []*clientTrack{lossTrack(media.NewH264Track(nil, nil, nil), 1, 3), lossTrack(aac, 1, 2, 3)}}
	if got := both.lossRate(media.TrackTitle); got != 1.0/6.0 {
		t.Fatalf("多轨没有该类型应合计，实际 %v", got)
	}
	if got := (&clientReceiver{}).lossRate(media.TrackVideo); got != 0 {
		t.Fatalf("没有轨道应为 0，实际 %v", got)
	}
}

// TestPullerPublishReceiverRace 重连时一边配置新接收端一边查询丢包率：旧统计在配置开始时就清掉，
// 查询只会看到「没有」或「配置完成的新接收端」，跑 -race 不允许有数据竞争。
func TestPullerPublishReceiverRace(t *testing.T) {
	t.Parallel()
	p := &Puller{}
	p.receiver.Store(&clientReceiver{order: []*clientTrack{lossTrack(media.NewH264Track(nil, nil, nil), 1, 2, 3, 6)}})
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				p.LossRate(media.TrackVideo)
			}
		}
	}()
	r := &clientReceiver{control: &clientControl{}, tracks: make(map[uint8]*clientTrack)}
	r.mux = rtmpmedia.NewMuxer(rtmpmedia.Config{DirectProxy: true}, func(*rtmp.Packet) {})
	sdp := "v=0\r\ns=-\r\nt=0 0\r\nm=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=fmtp:96 packetization-mode=1;sprop-parameter-sets=Z0IAH5WoFAFuQA==,aM48gA==\r\na=control:trackID=0\r\n"
	err := p.publishReceiver(r, []byte(sdp))
	close(stop)
	<-done
	if err != nil {
		t.Fatal(err)
	}
	if p.receiver.Load() != r || len(r.order) != 1 {
		t.Fatalf("配置成功后应发布新接收端，轨道 %d 条", len(r.order))
	}
	if err := p.publishReceiver(&clientReceiver{control: &clientControl{}}, []byte("v=0\r\ns=-\r\nt=0 0\r\n")); err == nil || p.receiver.Load() != nil {
		t.Fatalf("没有轨道的配置应失败且不留下旧统计：%v", err)
	}
}
