package media

import (
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// statsGolden 是 media_stats 金样的结构：每个场景是一串帧，期望每输入一帧后的统计值。
type statsGolden struct {
	Probe    string `json:"probe"`
	Upstream string `json:"upstream"`
	Cases    []struct {
		Name  string `json:"name"`
		Input struct {
			Frames []struct {
				Codec  int   `json:"codec"`
				DTS    int64 `json:"dts"`
				PTS    int64 `json:"pts"`
				Key    bool  `json:"key"`
				Config bool  `json:"config"`
				Drop   bool  `json:"drop"`
			} `json:"frames"`
		} `json:"input"`
		Expect struct {
			Steps []struct {
				Frames    uint64 `json:"frames"`
				KeyFrames uint64 `json:"key_frames"`
				GopSize   int    `json:"gop_size"`
				Duration  int64  `json:"duration"`
			} `json:"steps"`
		} `json:"expect"`
	} `json:"cases"`
}

// TestTrackStatsMatchOfficial 把官方 FrameDispatcher 的统计金样逐帧回放：
// 帧数、关键帧数、GOP 大小、时长（含时间戳跳变、回退、重复、PTS 为 0、B 帧偏移等场景）都必须一致。
// gop_interval_ms 取决于真实时钟，金样里没有，另在 TestTrackStatsGopInterval 用假时钟验证。
func TestTrackStatsMatchOfficial(t *testing.T) {
	var g statsGolden
	if err := golden.Load("media_stats", &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Cases) < 10 {
		t.Fatalf("金样场景只有 %d 个", len(g.Cases))
	}
	for _, c := range g.Cases {
		t.Run(c.Name, func(t *testing.T) {
			s := newTrackStats(nil)
			if len(c.Input.Frames) != len(c.Expect.Steps) {
				t.Fatalf("帧数 %d 与期望步数 %d 不一致", len(c.Input.Frames), len(c.Expect.Steps))
			}
			for i, f := range c.Input.Frames {
				video := CodecID(f.Codec).TrackType() == TrackVideo
				s.record(uint64(f.DTS), video, f.Key, f.Config, f.Drop)
				want := c.Expect.Steps[i]
				if s.frames != want.Frames || s.keyFrames != want.KeyFrames || s.gopSize != want.GopSize || s.duration() != want.Duration {
					t.Fatalf("第 %d 帧后: Go 版 frames=%d key=%d gop=%d duration=%d，官方 frames=%d key=%d gop=%d duration=%d",
						i, s.frames, s.keyFrames, s.gopSize, s.duration(), want.Frames, want.KeyFrames, want.GopSize, want.Duration)
				}
			}
		})
	}
}

// TestTrackStatsGopInterval 用假时钟验证 GOP 间隔：第一个关键帧量的是轨道创建到它的时间，
// 之后每个关键帧量的是和上一个关键帧之间的时间。
func TestTrackStatsGopInterval(t *testing.T) {
	now := time.Unix(1000, 0)
	clock := func() time.Time { return now }
	s := newTrackStats(clock)
	now = now.Add(120 * time.Millisecond)
	s.record(0, true, true, false, false)
	if s.gopInterval != 120 {
		t.Fatalf("第一个关键帧的间隔 = %d，期望 120", s.gopInterval)
	}
	now = now.Add(1000 * time.Millisecond)
	s.record(1000, true, true, false, false)
	if s.gopInterval != 1000 {
		t.Fatalf("第二个关键帧的间隔 = %d，期望 1000", s.gopInterval)
	}
}

// TestRoundFPS 官方规则：帧率大于 1 时四舍五入；不大于 1 且有 GOP 间隔时用 GOP 反推；都没有时是 0。
func TestRoundFPS(t *testing.T) {
	cases := []struct {
		fps      float32
		gop, ivl int
		want     float64
	}{
		{25, 0, 0, 25},
		{29.97, 0, 0, 30},
		{24.5, 0, 0, 25},
		{0, 25, 1000, 25},
		{0.5, 30, 1000, 30},
		{1, 15, 500, 30},
		{0, 0, 0, 0},
		{0, 25, 0, 0},
	}
	for _, c := range cases {
		if got := roundFPS(c.fps, c.gop, c.ivl); got != c.want {
			t.Errorf("roundFPS(%v,%d,%d) = %v，期望 %v", c.fps, c.gop, c.ivl, got, c.want)
		}
	}
}
