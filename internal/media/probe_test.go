package media

import (
	"context"
	"errors"
	"testing"
)

// probeFake 是同时支持观看者列表和抓帧的来源。
type probeFake struct {
	fakeOrigin
	frames []FrameInfo
}

// Players 返回一个固定的观看者。
func (p *probeFake) Players() []Player { return []Player{{TypeID: "x"}} }

// Probe 返回预设的帧，ctx 已取消时返回错误。
func (p *probeFake) Probe(ctx context.Context, _ uint32) ([]FrameInfo, error) {
	return p.frames, ctx.Err()
}

// TestSourcePlayersAndProbe 来源不支持时观看者为空、抓帧返回 ErrNoProber；支持时原样转发，取消的 ctx 返回错误。
func TestSourcePlayersAndProbe(t *testing.T) {
	s := newTestSource(SchemaRTMP, "a")
	if s.Players() != nil {
		t.Error("没有来源时观看者应为空")
	}
	if _, err := s.Probe(context.Background(), 10); !errors.Is(err, ErrNoProber) {
		t.Errorf("没有来源应返回 ErrNoProber: %v", err)
	}
	s.SetOrigin(&fakeOrigin{})
	if _, err := s.Probe(context.Background(), 10); !errors.Is(err, ErrNoProber) {
		t.Errorf("来源不支持应返回 ErrNoProber: %v", err)
	}
	s.SetOrigin(&probeFake{frames: []FrameInfo{{Codec: CodecH264, KeyFrame: true}}})
	if got := s.Players(); len(got) != 1 || got[0].TypeID != "x" {
		t.Errorf("观看者没转发: %v", got)
	}
	frames, err := s.Probe(context.Background(), 10)
	if err != nil || len(frames) != 1 || !frames[0].KeyFrame {
		t.Errorf("抓帧没转发: %v %v", frames, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Probe(ctx, 10); !errors.Is(err, context.Canceled) {
		t.Errorf("ctx 取消应返回错误: %v", err)
	}
}
