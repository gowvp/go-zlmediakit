package rtspserver

import (
	"bytes"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

// TestBridgeCodec 用静态负载验证没有 rtpmap 时的选轨，错误编码不能混入同类型轨道。
func TestBridgeCodec(t *testing.T) {
	srv := NewServer(ServerConfig{AudioMTU: 600})
	s := &session{srv: srv, stream: &live{}}
	if err := s.sendFrame(media.Frame{Codec: media.CodecAAC}); err != nil {
		t.Fatal(err)
	}
	desc := rtsp.ParseSDP("m=audio 0 RTP/AVP 8\r\na=control:trackID=0\r\n").AvailableTracks()[0]
	if err := srv.packetizer(s.stream, desc); err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte{0x55}, 160)
	for _, codec := range []media.CodecID{media.CodecAAC, media.CodecG711U} {
		if err := s.sendFrame(media.Frame{Codec: codec, Data: data}); err != nil {
			t.Fatal(err)
		}
		if s.stream.latest[media.TrackAudio].Load() != nil {
			t.Fatalf("混入了 %s", codec.Name())
		}
	}
	if err := s.sendFrame(media.Frame{Codec: media.CodecG711A, Data: data}); err != nil {
		t.Fatal(err)
	}
	p := s.stream.latest[media.TrackAudio].Load()
	if p == nil || p.RTP()[1] != 8 || !bytes.Equal(p.Payload(), data) {
		t.Fatal("PCMA 的负载类型或采样数据错误")
	}
}

// TestBridgeDelayedKey 让真实打包器延后一帧吐包，检查关键帧起点只落在 SPS 上，不能提前落到 P 帧。
func TestBridgeDelayedKey(t *testing.T) {
	maker, err := rtp.NewMaker(rtp.MakerConfig{MTU: 1200, SampleRate: 90000})
	if err != nil {
		t.Fatal(err)
	}
	enc := rtp.NewH264Encoder(maker, rtp.VideoOptions{StapA: true})
	var keys []byte
	for idx, kind := range []byte{7, 8, 5, 1, 1, 7, 8, 5, 1, 1} {
		f := media.Frame{Codec: media.CodecH264, Data: []byte{kind, 0x80}, DTS: uint64(idx * 40)}
		for i, p := range enc.Input(f) {
			if packetKey(f, i, p) {
				keys = append(keys, p.Payload()[3]&31)
			}
		}
	}
	if !bytes.Equal(keys, []byte{7, 7}) {
		t.Fatalf("关键帧起点 NAL=%v，应为两个 SPS", keys)
	}
}

// TestBridgeDelayedKeyH265 让 H.265 打包器同样延后一帧吐包，检查关键帧起点只落在 VPS 上，
// 参数集后面的 IDR 包和后续 P 帧都不能被标成起点，否则转协议的合并写会在错误位置刷出。
func TestBridgeDelayedKeyH265(t *testing.T) {
	maker, err := rtp.NewMaker(rtp.MakerConfig{MTU: 1200, SampleRate: 90000})
	if err != nil {
		t.Fatal(err)
	}
	enc := rtp.NewH265Encoder(maker, rtp.VideoOptions{})
	var keys []byte
	// NAL 类型：VPS=32、SPS=33、PPS=34、IDR_W_RADL=19、TRAIL_R=1。
	for idx, kind := range []byte{32, 33, 34, 19, 1, 1, 32, 33, 34, 19, 1, 1} {
		f := media.Frame{Codec: media.CodecH265, Data: []byte{kind << 1, 0x01, 0x80}, DTS: uint64(idx * 40)}
		for i, p := range enc.Input(f) {
			if packetKey(f, i, p) {
				keys = append(keys, p.Payload()[0]>>1&0x3f)
			}
		}
	}
	for _, p := range enc.Flush() {
		if p.KeyStart {
			keys = append(keys, p.Payload()[0]>>1&0x3f)
		}
	}
	if !bytes.Equal(keys, []byte{32, 32}) {
		t.Fatalf("关键帧起点 NAL=%v，应为两个 VPS", keys)
	}
}
