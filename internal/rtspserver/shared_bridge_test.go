package rtspserver

import (
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

// TestSharedBridgeReadersAndSequence checks one live packetizer, actual logical reader
// counts, late joins, stable SSRC/sequence, source-end teardown and demand restart.
// TestSharedBridgeReadersAndSequence 验证同源多读者共享打包、RTP序列和读者生命周期。
func TestSharedBridgeReadersAndSequence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		demand bool
	}{{"demand", true}, {"always", false}} {
		t.Run(tc.name, func(t *testing.T) { testSharedBridge(t, tc.demand) })
	}
}

// testSharedBridge 构造共享转封装场景，核对读者数、序列、关键帧和断开释放。
// 允许超长：共享两观看连接的序列、GOP、RTCP与生命周期需要同一实例验证。
func testSharedBridge(t *testing.T, demand bool) {
	tuple := media.MediaTuple{App: "live", Stream: "shared"}
	mux := media.NewMuxer(tuple, media.ProtocolOption{EnableAudio: true, RTSPDemand: demand}, nil, media.MuxerConfig{GopCache: 3}, media.MuxerEvents{})
	defer mux.Close()
	track, err := media.NewG711Track(media.CodecG711A, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !mux.Sink().AddTrack(track) {
		t.Fatal("track")
	}
	if _, err := mux.Sink().InputFrame(media.Frame{Codec: media.CodecG711A, DTS: 1, Data: make([]byte, 160)}); err != nil {
		t.Fatal(err)
	}
	if err := mux.Sink().AddTrackCompleted(); err != nil {
		t.Fatal(err)
	}
	src := media.NewSource(media.SchemaRTSP, tuple, false, nil)
	srv := NewServer(ServerConfig{AudioMTU: 600, Merge: func() MergeConfig { return MergeConfig{LowLatency: true} }})
	newSession := func() *session {
		out := &live{tracks: rtsp.ParseSDP("m=audio 0 RTP/AVP 8\r\na=control:trackID=0\r\n").AvailableTracks(), sdp: "shared"}
		for _, desc := range out.tracks {
			if err := srv.packetizer(out, desc); err != nil {
				t.Fatal(err)
			}
		}
		s := &session{source: src, srv: srv}
		s.stream = s.acquireBridge(mux, out)
		return s
	}
	s1, s2 := newSession(), newSession()
	expectGOPs := 3
	if demand {
		expectGOPs = 1
	}
	if s1.bridge.replayGOPs != expectGOPs {
		t.Fatal("回放GOP数量改变")
	}
	mcast := newSession()
	if err := mcast.privateBridgeForMulticast(); err != nil {
		t.Fatal(err)
	}
	if mcast.bridge != nil || mcast.stream == s1.stream || mcast.stream.packets != nil {
		t.Fatal("组播误用了单播共享打包器")
	}
	defer s1.releaseBridge()
	defer s2.releaseBridge()
	if s1.stream != s2.stream || mux.TotalReaders() != 0 {
		t.Fatal("未播放就启动或者未共享")
	}
	s1.activateBridge()
	s2.activateBridge()
	if mux.TotalReaders() != 2 {
		t.Fatalf("共享读者数=%d", mux.TotalReaders())
	}
	_, a := s1.stream.SubscribePackets()
	defer a.Close()
	_, b := s2.stream.SubscribePackets()
	defer b.Close()
	feed := func(at uint64) {
		for i := range 4 {
			if _, err := mux.Sink().InputFrame(media.Frame{Codec: media.CodecG711A, DTS: at + uint64(i*20), Data: make([]byte, 160)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	next := func(sub *ring.Subscriber[*rtp.Packet]) *rtp.Packet {
		select {
		case item, ok := <-sub.C():
			if !ok || item.Data == nil {
				t.Fatal("共享包环意外终止")
			}
			return item.Data
		case <-time.After(3 * time.Second):
			t.Fatal("共享包未到达")
			return nil
		}
	}
	feed(100)
	x, y := next(a), next(b)
	if x != y || x.SSRC() != s1.stream.ssrc[media.TrackAudio] || x.Seq() != y.Seq() || x.Stamp() != y.Stamp() {
		t.Fatal("两名观众未共享同一RTP包或同步源")
	}
	s3 := newSession()
	defer s3.releaseBridge()
	s3.activateBridge()
	if s3.stream != s1.stream || mux.TotalReaders() != 3 {
		t.Fatal("晚加入没有共享正确人数")
	}
	_, late := s3.stream.SubscribePackets()
	defer late.Close()
	feed(200)
	z := next(late)
	if z.SSRC() != x.SSRC() {
		t.Fatal("晚加入同步源改变")
	}
	a.Close()
	s1.releaseBridge()
	if mux.TotalReaders() != 2 {
		t.Fatalf("退订后人数=%d", mux.TotalReaders())
	}
	b.Close()
	s2.releaseBridge()
	if mux.TotalReaders() != 1 {
		t.Fatalf("退订后人数=%d", mux.TotalReaders())
	}
	// 第四名已经DESCRIBE但没有PLAY，第三名是最后真实读者。
	s4 := newSession()
	defer s4.releaseBridge()
	late.Close()
	s3.releaseBridge()
	if mux.TotalReaders() != 0 || len(srv.bridges) != 1 || s4.bridge.sub != nil || len(s4.stream.packets.Cached()) != 0 {
		t.Fatal("最后活跃读者退出未清理共享生产者/缓存")
	}
	s4.activateBridge()
	if mux.TotalReaders() != 1 {
		t.Fatal("再次按需观看未启动")
	}
	_, again := s4.stream.SubscribePackets()
	defer again.Close()
	feed(300)
	if p := next(again); p.SSRC() != x.SSRC() {
		t.Fatal("待播放会话重新启动后SSRC变化")
	}
	mux.Close()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-again.C():
			if !ok {
				s4.releaseBridge()
				if len(srv.bridges) != 0 || mux.TotalReaders() != 0 {
					t.Fatal("源关闭后共享桥未释放")
				}
				return
			}
		case <-deadline:
			t.Fatal("源关闭后共享订阅未结束")
		}
	}
}
