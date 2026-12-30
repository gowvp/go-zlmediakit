package webrtc

import (
	"bytes"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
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
				if p.Seq() == q.Seq() || p.Stamp() != q.Stamp() || p.Mark() != q.Mark() {
					t.Fatalf("fragment %d peer state", i)
				}
			}
		})
	}
}
