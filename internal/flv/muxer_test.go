package flv

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// stubSource 是只带配置帧和一条实时包的假 RTMP 源，用来测封装器不写网络。
type stubSource struct {
	rg      *ring.Ring[*rtmp.Packet]
	packets []*rtmp.Packet
}

// MetaData 返回固定元数据，满足封装器写 onMetaData 的需要。
func (s *stubSource) MetaData() (any, bool) {
	return rtmp.Object{"title": "t"}, true
}

// ConfigFrames 回调一条视频配置帧，模拟已就绪的 H264 流。
func (s *stubSource) ConfigFrames(fn func(*rtmp.Packet)) {
	fn(&rtmp.Packet{Type: rtmp.TypeVideo, Payload: []byte{0x17, 0x00}})
}

// Subscribe 订阅后再依次发送测试包，避免推流先于读取端就绪。
func (s *stubSource) Subscribe() *ring.Subscriber[*rtmp.Packet] {
	sub := s.rg.Subscribe(ring.SubOptions{NoCache: true})
	for _, pkt := range s.packets {
		s.rg.Write(pkt, pkt.IsVideoKeyFrame())
	}
	s.rg.Close()
	return sub
}

// TestMuxer_headerAndPump 先写头与元数据，再收到环上推送的一个标签。
func TestMuxer_headerAndPump(t *testing.T) {
	rg := ring.New[*rtmp.Packet](8, 1, nil)
	src := &stubSource{rg: rg}
	m := NewMuxer(src, 0)
	var buf bytes.Buffer
	if err := m.WriteHeaderBlock(&buf); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(buf.Bytes(), []byte("FLV")) {
		t.Fatal("缺少 FLV 头")
	}
	src.packets = []*rtmp.Packet{{Type: rtmp.TypeAudio, Timestamp: 10, Payload: []byte{0xaf, 0x01}}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var out bytes.Buffer
	if err := m.Pump(ctx, &out, nil); !errors.Is(err, ring.ErrRingClosed) {
		t.Fatalf("Pump: %v", err)
	}
	if out.Len() == 0 {
		t.Fatal("应有实时标签")
	}
}

// TestMuxer_startPTS 测试跳过早于 startPTS 时间戳的包。
func TestMuxer_startPTS(t *testing.T) {
	rg := ring.New[*rtmp.Packet](8, 1, nil)
	src := &stubSource{rg: rg}
	m := NewMuxer(src, 100)
	src.packets = []*rtmp.Packet{{Type: rtmp.TypeVideo, Timestamp: 50, Payload: []byte{0x27, 0x01}}, {Type: rtmp.TypeVideo, Timestamp: 100, Payload: []byte{0x17, 0x01}}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var out bytes.Buffer
	if err := m.Pump(ctx, &out, nil); !errors.Is(err, ring.ErrRingClosed) {
		t.Fatal(err)
	}
	if out.Len() != tagHeaderLen+2+prevTagLen || out.Bytes()[tagHeaderLen] != 0x17 {
		t.Fatalf("应只输出达到 startPTS 的包: %x", out.Bytes())
	}
}

// stubBothSource 同时提供视频与音频配置帧。
type stubBothSource struct {
	stubSource
}

// ConfigFrames 回调视频与音频配置帧。
func (s *stubBothSource) ConfigFrames(fn func(*rtmp.Packet)) {
	fn(&rtmp.Packet{Type: rtmp.TypeVideo, Payload: []byte{0x17, 0x00}})
	fn(&rtmp.Packet{Type: rtmp.TypeAudio, Payload: []byte{0xaf, 0x00}})
}

// TestMuxer_bothTrackFlags 校验同时包含音视频时的文件头。
func TestMuxer_bothTrackFlags(t *testing.T) {
	src := &stubBothSource{}
	m := NewMuxer(src, 0)
	var buf bytes.Buffer
	if err := m.WriteHeaderBlock(&buf); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	if len(b) < 5 || b[4] != 0x05 {
		t.Fatalf("标志位应为 0x05: %x", b[:5])
	}
}
