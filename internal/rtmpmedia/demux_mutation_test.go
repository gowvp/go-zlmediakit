package rtmpmedia

import (
	"errors"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// mockReadyTrack 是一个模拟就绪的视频轨道，用来验证无元数据时即使轨道就绪，在未收帧前也不宣布齐全。
type mockReadyTrack struct {
	media.Track
}

// Ready 模拟视频轨道已完成配置解析。
func (m *mockReadyTrack) Ready() bool { return true }

type mockVideoDec struct {
	tr media.Track
}

// Track 返回模拟视频轨。
func (m *mockVideoDec) Track() media.Track { return m.tr }

// Input 模拟视频包处理。
func (m *mockVideoDec) Input(*rtmp.Packet) error { return nil }

type mockAudioDec struct {
	tr media.Track
}

// Track 返回模拟音频轨。
func (m *mockAudioDec) Track() media.Track { return m.tr }

// Input 模拟音频包处理。
func (m *mockAudioDec) Input(*rtmp.Packet) error { return nil }

// TestDemuxer_VPxVideoSeenBeforeTracksDone (M2) 覆盖：对就绪的视频轨道，
// 即使音频已就绪，在首个真实视频帧到达之前 (d.videoSeen=false) 也不宣布轨道齐全，防止过早截断留帧。
func TestDemuxer_VPxVideoSeenBeforeTracksDone(t *testing.T) {
	t.Parallel()
	sink := &countSink{}
	d := NewDemuxer(Config{Sink: media.SinkConfig{WaitAudioData: time.Hour}}, sink, nil)

	d.videoDec = &mockVideoDec{tr: &mockReadyTrack{}}
	d.audioDec = &mockAudioDec{}
	d.audioSeen = true
	d.videoSeen = false

	// 视频帧尚未到达 (d.videoSeen 为 false) 时不应齐全
	d.maybeFinishTracksFromPackets()
	if sink.done != 0 {
		t.Fatalf("视频帧尚未到达前不应宣布轨道齐全，实际 sink.done=%d", sink.done)
	}

	// 模拟视频帧到达后触发，此时应齐全
	d.videoSeen = true
	d.maybeFinishTracksFromPackets()
	if sink.done != 1 {
		t.Fatalf("视频帧到达后轨道应当齐全，实际 sink.done=%d", sink.done)
	}
}

// TestStream_ResetProxyTracksClearsHeld (M9) 覆盖：拉流代理断开重置轨道时，
// 必须彻底清空上一轮未就绪期间残留的留存帧 (held) 和留存错误 (heldErr)，防止串入新轨道。
func TestStream_ResetProxyTracksClearsHeld(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	s := newStream(NewRegistry(cfg), "live/replay_held", cfg)
	s.heldErr = errors.New("old error")
	s.held.add(media.Frame{Codec: media.CodecH264, DTS: 100}, 10)

	if err := s.resetProxyTracks(); err != nil {
		t.Fatal(err)
	}
	if len(s.held.drain()) != 0 {
		t.Fatal("resetProxyTracks 后 held 应当被清空")
	}
	if s.heldErr != nil {
		t.Fatalf("resetProxyTracks 后 heldErr 应当为 nil，实际 %v", s.heldErr)
	}
}

// TestStream_WritePacketReturnsHeldErr (M10) 覆盖：writePacket 释放留存帧遇到下游分发错误时，
// 必须将 s.heldErr 返回给推流端并清除暂存状态，不吞没错误。
func TestStream_WritePacketReturnsHeldErr(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	s := newStream(NewRegistry(cfg), "live/held_err", cfg)
	s.heldErr = errors.New("mock held dispatch error")

	// 构造一个包触发 writePacket
	pkt := &rtmp.Packet{Type: rtmp.TypeVideo, Payload: []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0x65}}
	err := s.writePacket(pkt)
	if err == nil || err.Error() != "mock held dispatch error" {
		t.Fatalf("writePacket 应当返回 heldErr，实际: %v", err)
	}
	if s.heldErr != nil {
		t.Fatalf("heldErr 返回后应被清空，实际: %v", s.heldErr)
	}
}

// TestDemuxer_HoldingFramesRequiresNoMeta (M11) 覆盖：只要存在元数据 (hasMeta 为真)，
// 轨道识别遵循元数据规则，holdingFrames 必须返回 false，不走无元数据留帧逻辑。
func TestDemuxer_HoldingFramesRequiresNoMeta(t *testing.T) {
	t.Parallel()
	sink := &countSink{}
	d := NewDemuxer(Config{}, sink, nil)
	d.makeVideoDecoder(media.CodecH264, 0)
	d.makeAudioDecoder(media.CodecAAC, audioSpec{})

	// 无元数据时，音视频轨都建出且未齐全时应当留帧
	if !d.holdingFrames() {
		t.Fatal("无元数据且轨道未齐全是应当留帧")
	}

	// 存在元数据时，不允许 holdingFrames
	d.hasMeta = true
	if d.holdingFrames() {
		t.Fatal("已收到元数据时不应当 holdingFrames")
	}
}

// TestStream_ReleaseHeldDispatchError (M10覆盖率) 覆盖：releaseHeld 补发留存帧时，
// 如果 dispatchFrame 返回错误，必须将该错误记录到 s.heldErr 中，覆盖 source.go:167 行，
// 并在随后的 writePacket 中交回推流端。
func TestStream_ReleaseHeldDispatchError(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	s := newStream(NewRegistry(cfg), "live/release_held_err", cfg)

	// 设置一个返回错误的 startup sink 模拟分发失败
	s.startupErr = errors.New("mock dispatch error")
	s.startup = media.NewSink(media.SinkConfig{}, media.SinkHandler{}, nil)

	// 放入留存帧
	s.held.add(media.Frame{Codec: media.CodecH264, DTS: 100}, 10)

	// 调用 releaseHeld，必须触发 s.heldErr = err 分支
	s.releaseHeld()

	if s.heldErr == nil || s.heldErr.Error() != "mock dispatch error" {
		t.Fatalf("releaseHeld 应当记录 dispatchFrame 的错误到 heldErr，实际: %v", s.heldErr)
	}

	// 验证随后的 writePacket 正确交回错误
	pkt := &rtmp.Packet{Type: rtmp.TypeVideo, Payload: []byte{0x17, 0x01, 0x00, 0x00, 0x00, 0x65}}
	err := s.writePacket(pkt)
	if err == nil || err.Error() != "mock dispatch error" {
		t.Fatalf("writePacket 应当交回 heldErr，实际: %v", err)
	}
	if s.heldErr != nil {
		t.Fatalf("writePacket 返回后 heldErr 应当清空，实际: %v", s.heldErr)
	}
}
