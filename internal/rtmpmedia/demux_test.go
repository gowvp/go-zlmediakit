package rtmpmedia

import (
	"errors"
	"testing"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// collectSink 记下登记过的轨道，用来检查解复用器建出来的轨道。
type collectSink struct{ tracks []media.Track }

// OnTrack 记下轨道。
func (c *collectSink) OnTrack(t media.Track) { c.tracks = append(c.tracks, t) }

// OnFrame 丢弃帧，这里只关心轨道。
func (c *collectSink) OnFrame(media.Frame) error { return nil }

// OnTracksDone 空实现，满足 FrameSink。
func (c *collectSink) OnTracksDone() {}

// TestDemuxer_unknownFirstVideo 第一个视频包的编码不认识时不建轨道、不报错，等后面能认的包到了再建（官方 RtmpDemuxer::inputRtmp 的行为，
// 对照官方的黑盒用例见 conformance 的 meta_no_codec_ids_unknown_first_packets）。
func TestDemuxer_unknownFirstVideo(t *testing.T) {
	t.Parallel()
	sink := &collectSink{}
	d := NewDemuxer(Config{}, sink, nil)
	if err := d.InputRtmp(&rtmp.Packet{Type: rtmp.TypeVideo, Payload: []byte{0x19, 0, 0, 0, 0, 1, 2, 3}}); err != nil {
		t.Fatalf("不认识的第一个视频包不应报错: %v", err)
	}
	if len(sink.tracks) != 0 {
		t.Fatalf("不认识的视频包不应建轨道，得到 %d 路", len(sink.tracks))
	}
	if err := d.InputRtmp(&rtmp.Packet{Type: rtmp.TypeVideo, Payload: w.H264Config()}); err != nil {
		t.Fatal(err)
	}
	if len(sink.tracks) != 1 || sink.tracks[0].Codec() != media.CodecH264 {
		t.Fatalf("后面的 H264 配置包应当建出 H264 轨道，得到 %v", sink.tracks)
	}
}

// TestDemuxer_malformedFirstVideo 还没建出视频轨时，空包、带增强标志却不比 5 字节增强头更长的视频包要返回错误，
// 推流连接随之断开（官方 parseVideoRtmpPacket 的长度校验会抛异常，对照官方的黑盒用例见 conformance 的
// video_short_enhanced_first_packet、video_header_only_enhanced_first_packet）；报错的包不建轨道，后面合法的配置包仍能建出轨道。
func TestDemuxer_malformedFirstVideo(t *testing.T) {
	t.Parallel()
	sink := &collectSink{}
	d := NewDemuxer(Config{}, sink, nil)
	for _, payload := range [][]byte{nil, {0x90}, {0x90, 'h', 'v', 'c'}, {0x90, 'h', 'v', 'c', '1'}} {
		if err := d.InputRtmp(&rtmp.Packet{Type: rtmp.TypeVideo, Payload: payload}); !errors.Is(err, errShortVideoPacket) {
			t.Fatalf("载荷 % x 应返回 errShortVideoPacket，得到 %v", payload, err)
		}
	}
	if len(sink.tracks) != 0 {
		t.Fatalf("畸形包不应建出轨道，得到 %d 路", len(sink.tracks))
	}
	if err := d.InputRtmp(&rtmp.Packet{Type: rtmp.TypeVideo, Payload: w.H264Config()}); err != nil {
		t.Fatal(err)
	}
	if len(sink.tracks) != 1 {
		t.Fatalf("后面的合法配置包应当建出轨道，得到 %d 路", len(sink.tracks))
	}
}

// TestDemuxer_shortVideoAfterTrack 视频轨已经建好之后，短的视频包不再走首包的长度校验，由解码器自己处理，不影响推流。
func TestDemuxer_shortVideoAfterTrack(t *testing.T) {
	t.Parallel()
	d := NewDemuxer(Config{}, &collectSink{}, nil)
	if err := d.InputRtmp(&rtmp.Packet{Type: rtmp.TypeVideo, Payload: w.H264Config()}); err != nil {
		t.Fatal(err)
	}
	if err := d.InputRtmp(&rtmp.Packet{Type: rtmp.TypeVideo, Payload: []byte{0x27}}); errors.Is(err, errShortVideoPacket) {
		t.Fatalf("已有视频轨时不应再按首包规则报错: %v", err)
	}
}
