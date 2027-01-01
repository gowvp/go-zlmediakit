package webrtc

import (
	"bytes"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	pionrtp "github.com/pion/rtp"
	"github.com/pion/sdp/v3"
)

// sharedNALPublished 通过真实媒体帧环分发同一NAL，保留源帧所有权和正常队列边界。
// 允许超长：源帧发布和双订阅读取作为完整测试装置。
func sharedNALPublished(t *testing.T, codec media.CodecID) (media.Frame, media.Frame) {
	t.Helper()
	mux := media.NewMuxer(media.MediaTuple{Vhost: media.DefaultVhost, App: "test", Stream: "shared-nal"}, media.ProtocolOption{MaxTrack: 1}, nil, media.MuxerConfig{Sink: media.SinkConfig{UnreadyFrameCache: 100, WaitTrackReady: time.Second, WaitAddTrack: time.Second, WaitAudioData: time.Second}}, media.MuxerEvents{})
	t.Cleanup(mux.Close)
	var tr media.Track
	var nal []byte
	if codec == media.CodecH264 {
		tr = media.NewH264Track([]byte{0x67, 0x42, 0, 0x1f}, []byte{0x68, 0xce, 0x3c, 0x80}, nil)
		nal = append([]byte{0x65, 0x80}, bytes.Repeat([]byte{0x44}, 4200)...)
	} else {
		cfg := [][]byte{{0x40, 1, 1}, {0x42, 1, 1}, {0x44, 1, 1}}
		tr = media.NewH265Track(cfg[0], cfg[1], cfg[2], nil)
		nal = append([]byte{0x26, 1, 0x80}, bytes.Repeat([]byte{0x44}, 4200)...)
	}
	if !mux.Sink().AddTrack(tr) {
		t.Fatal("add track")
	}
	if err := mux.Sink().AddTrackCompleted(); err != nil {
		t.Fatal(err)
	}
	a, b := mux.Subscribe(ring.SubOptions{NoCache: true}), mux.Subscribe(ring.SubOptions{NoCache: true})
	t.Cleanup(a.Close)
	t.Cleanup(b.Close)
	if err := mux.Sink().InputDecodedFrame(media.Frame{Codec: codec, Data: nal, PTS: 100, DTS: 100}); err != nil {
		t.Fatal(err)
	}
	read := func(s *ring.Subscriber[media.FrameRef]) media.Frame {
		t.Helper()
		timeout := time.NewTimer(time.Second)
		defer timeout.Stop()
		for {
			select {
			case it := <-s.C():
				f := it.Data.Value()
				if bytes.Equal(f.Payload(), nal) {
					return f
				}
			case <-timeout.C:
				t.Fatal("published frame not received")
			}
		}
	}
	return read(a), read(b)
}

// TestSharedRTPPayload 是优化的辨别测试：两个播放会话同一NAL分片实际共享底层载荷，头部仍按自己的协商与序号生成。
// 允许超长：同一场景逐包验证两路独立头部、序列和负载所有权。
func TestSharedRTPPayload(t *testing.T) {
	for _, codec := range []media.CodecID{media.CodecH264, media.CodecH265} {
		t.Run(codec.Name(), func(t *testing.T) {
			a, b := sharedNALPublished(t, codec)
			one, two := &playTrack{codec: codec, playback: true, plan: sdp.Codec{ClockRate: 90000, PayloadType: 96}}, &playTrack{codec: codec, playback: true, plan: sdp.Codec{ClockRate: 90000, PayloadType: 101}}
			for _, tr := range []*playTrack{one, two} {
				if err := tr.packetizer(config.New().Snapshot()); err != nil {
					t.Fatal(err)
				}
			}
			// 第二位观众此前已编码一个独立NAL，序号应与第一位不同。
			pre := media.Frame{Codec: codec, Data: []byte{0x41, 1, 0x80}, PTS: 50, DTS: 50}
			if codec == media.CodecH265 {
				pre.Data[0] = 0x02
			}
			two.encode(pre)
			one.encode(a)
			prior := two.encode(b)
			if len(prior) == 0 {
				t.Fatal("previous NAL not emitted")
			}
			tail := pre
			tail.PTS = 200
			left, right := one.encode(tail), two.encode(tail)
			if len(left) < 2 || len(right) != len(left) {
				t.Fatalf("bad fragments %d/%d", len(left), len(right))
			}
			for i, p := range left {
				q := right[i]
				if !bytes.Equal(p.Payload(), q.Payload()) || &p.Payload()[0] != &q.Payload()[0] {
					t.Fatalf("fragment %d payload not shared", i)
				}
				var px, qx pionrtp.Packet
				if err := p.ToPion(&px); err != nil {
					t.Fatal(err)
				}
				if err := q.ToPion(&qx); err != nil {
					t.Fatal(err)
				}
				if px.PayloadType != 96 || qx.PayloadType != 101 {
					t.Fatal("peer PT was shared")
				}
				px.SSRC = 999
				if qx.SSRC == 999 {
					t.Fatal("header was shared")
				}
				if p.Seq() == q.Seq() || p.Stamp() != q.Stamp() || p.Mark() != q.Mark() {
					t.Fatalf("fragment %d peer state", i)
				}
			}
		})
	}
}

// TestSharedRTPMarkerPerPeer 同一NAL因加入时机不同可以有两个不同的帧结束位，负载仍只保留一份。
func TestSharedRTPMarkerPerPeer(t *testing.T) {
	a, b := sharedNALPublished(t, media.CodecH264)
	tracks := []*playTrack{{codec: media.CodecH264, playback: true, plan: sdp.Codec{ClockRate: 90000, PayloadType: 96}}, {codec: media.CodecH264, playback: true, plan: sdp.Codec{ClockRate: 90000, PayloadType: 96}}}
	for _, tr := range tracks {
		if err := tr.packetizer(config.New().Snapshot()); err != nil {
			t.Fatal(err)
		}
	}
	tracks[0].encode(a)
	tracks[1].encode(b)
	same := media.Frame{Codec: media.CodecH264, Data: []byte{0x41, 0x80}, PTS: a.PTS, DTS: a.DTS}
	next := same
	next.PTS++
	left, right := tracks[0].encode(same), tracks[1].encode(next)
	if len(left) < 2 || len(right) != len(left) {
		t.Fatal("wrong fragments")
	}
	lastA, lastB := left[len(left)-1], right[len(right)-1]
	if lastA.Mark() || !lastB.Mark() {
		t.Fatal("marker improperly shared")
	}
	if &lastA.Payload()[0] != &lastB.Payload()[0] {
		t.Fatal("payload not shared")
	}
}

// TestSharedRTPFiftyPeers 用一份真实发布的源帧驱动50个独立打包器，逐个确认同一分片只引用同一份负载。
func TestSharedRTPFiftyPeers(t *testing.T) {
	for _, codec := range []media.CodecID{media.CodecH264, media.CodecH265} {
		t.Run(codec.Name(), func(t *testing.T) {
			src, second := sharedNALPublished(t, codec)
			if len(src.Payload()) == 0 || !bytes.Equal(src.Payload(), second.Payload()) || src.PTS != second.PTS {
				t.Fatal("second subscriber received a different source frame")
			}
			tail := media.Frame{Codec: codec, Data: []byte{0x41, 0x80}, PTS: 200, DTS: 200}
			if codec == media.CodecH265 {
				tail.Data = []byte{0x02, 1, 0x80}
			}
			var first [][]byte
			for peer := range 50 {
				pt := uint8(96 + peer%16)
				tr := &playTrack{codec: codec, playback: true, plan: sdp.Codec{ClockRate: 90000, PayloadType: pt}}
				if err := tr.packetizer(config.New().Snapshot()); err != nil {
					t.Fatal(err)
				}
				tr.encode(src)
				fragments := tr.encode(tail)
				if len(fragments) < 2 || (peer != 0 && len(fragments) != len(first)) {
					t.Fatal("wrong fragments")
				}
				for j, frag := range fragments {
					var packet pionrtp.Packet
					if err := frag.ToPion(&packet); err != nil || packet.PayloadType != pt {
						t.Fatal("invalid peer packet", err)
					}
					if peer == 0 {
						first = append(first, packet.Payload)
					} else if &packet.Payload[0] != &first[j][0] {
						t.Fatalf("peer %d fragment %d copied", peer, j)
					}
				}
			}
		})
	}
}
