package media

import (
	"context"
	"errors"
	"sync"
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

// TestAttachPlayer 验证登记的观看者先于来源自带的列表，重复注销只生效一次，返回的是独立快照。
func TestAttachPlayer(t *testing.T) {
	src := NewSource(SchemaRTSP, MediaTuple{Vhost: DefaultVhost, App: "a", Stream: "s"}, false, nil)
	if src.Players() != nil {
		t.Fatal("没有观看者时应返回 nil")
	}
	stopA := src.AttachPlayer(Player{TypeID: "a"})
	stopB := src.AttachPlayer(Player{TypeID: "a"})
	src.SetOrigin(&probeFake{})
	got := src.Players()
	if len(got) != 3 || got[2].TypeID != "x" {
		t.Fatalf("列表不对 %v", got)
	}
	got[0].TypeID = "changed"
	stopA()
	stopA()
	if live := src.Players(); len(live) != 2 || live[0].TypeID != "a" {
		t.Fatalf("重复注销误删了别的观看者 %v", live)
	}
	stopB()
	if live := src.Players(); len(live) != 1 {
		t.Fatalf("注销后仍有登记的观看者 %v", live)
	}
}

// TestAttachPlayerConcurrent 多个会话同时登记和注销，用 -race 检查登记表没有数据竞争。
func TestAttachPlayerConcurrent(t *testing.T) {
	src := NewSource(SchemaRTSP, MediaTuple{Vhost: DefaultVhost, App: "a", Stream: "s"}, false, nil)
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			stop := src.AttachPlayer(Player{TypeID: "c"})
			_ = src.Players() // 尽力清理：只为触发并发读
			stop()
		})
	}
	wg.Wait()
	if n := len(src.Players()); n != 0 {
		t.Fatalf("并发注销后还剩 %d 个", n)
	}
}
