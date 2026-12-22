package conformance

import (
	"context"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// mergeReplayFirst、mergeReplayWatch 是第一次推流时长和重推后新观众的观察时长。
	mergeReplayFirst = 4 * time.Second
	mergeReplayWatch = 3 * time.Second
	// mergeReplayGap 是断流后等多久再采样，足以让服务端处理连接关闭，又短于默认的续推保留时间。
	mergeReplayGap = 2 * time.Second
)

// mergeReplayStop 结束一次推流并等推流端退出。
func mergeReplayStop(cancel context.CancelFunc, done <-chan error) error {
	cancel()
	return <-done
}

// mergeReplayHas 判断观众是否已经收到过媒体包。
func mergeReplayHas(v *rtspMergeViewer) bool { return len(v.snapshot()) > 0 }

// mergeReplayClosed 非阻塞地判断观众的连接是否已被服务端关闭。
func mergeReplayClosed(v *rtspMergeViewer) bool {
	select {
	case <-v.done:
		return true
	default:
		return false
	}
}

// mergeReplayFirstPush 推第一路流并让第一个观众开始播放，等它收到数据后再断流。
func mergeReplayFirstPush(ctx context.Context, t *testing.T, srv harness.Server) (*rtspMergeViewer, error) {
	pushCtx, cancel := context.WithTimeout(ctx, mergeReplayFirst+rtspMergeDeadline)
	_, _, done, err := rtspMergeStartPush(pushCtx, srv, mergeReplayFirst, true)
	if err != nil {
		cancel()
		return nil, err
	}
	if err := rtspMergeWaitOnline(pushCtx, srv); err != nil {
		cancel()
		return nil, err
	}
	v, err := rtspMergePlay(ctx, srv)
	if err != nil {
		cancel()
		return nil, err
	}
	shellWaitFor(t, "第一个观众收到数据", func() bool { return mergeReplayHas(v) })
	return v, mergeReplayStop(cancel, done)
}

// mergeReplayRepush 在原流名上重新推流，新观众从头播放 mergeReplayWatch 时长，返回新观众的完整性。
func mergeReplayRepush(ctx context.Context, srv harness.Server) (complete bool, err error) {
	pushCtx, cancel := context.WithTimeout(ctx, mergeReplayWatch+rtspMergeDeadline)
	defer cancel()
	pusher, _, done, err := rtspMergeStartPush(pushCtx, srv, mergeReplayWatch+rtspMergeSettle+time.Second, true)
	if err != nil {
		return false, err
	}
	if err := rtspMergeWaitOnline(pushCtx, srv); err != nil {
		return false, err
	}
	begin := time.Now()
	v, err := rtspMergePlay(ctx, srv)
	if err != nil {
		return false, err
	}
	<-time.After(mergeReplayWatch + rtspMergeSettle)
	end := time.Now()
	if err := mergeReplayStop(cancel, done); err != nil {
		return false, err
	}
	return rtspMergeAnalyze(pusher, v.snapshot(), begin.Add(rtspMergeSettle), end).Complete, nil
}

// mergeReplayRun 依次：推流并播放，断流，等一小会儿采样，重推，新观众播放；返回每个阶段对外可见的结果。
func mergeReplayRun(t *testing.T, srv harness.Server) (any, error) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first, err := mergeReplayFirstPush(ctx, t, srv)
	if err != nil {
		return nil, err
	}
	<-time.After(mergeReplayGap)
	online, err := rtspMergeOnline(srv)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"online_after_stop": online, "first_viewer_closed_after_stop": mergeReplayClosed(first)}
	complete, err := mergeReplayRepush(ctx, srv)
	if err != nil {
		return nil, err
	}
	out["second_viewer_complete"] = complete
	out["first_viewer_closed_after_repush"] = mergeReplayClosed(first)
	out["alive"] = srv.Alive() == nil
	return out, nil
}

// TestRTSPMergeReplay 核对断流重推与重新播放：推流端断开后，观众连接与流的在线状态按官方的保留策略变化
// （continue_push_ms 为 0 时立即注销，默认值会保留一段时间），重推后新观众拿到序号连续、时间戳不回退的音视频。
func TestRTSPMergeReplay(t *testing.T) {
	for _, mode := range []struct{ name, keep string }{{"continue0", "0"}, {"continueDefault", ""}} {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			cfg := []harness.ConfigOverlay{hlsOverlay("general", "mergeWriteMS", "100")}
			if mode.keep != "" {
				cfg = append(cfg, hlsOverlay("protocol", "continue_push_ms", mode.keep))
			}
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "断流重推与重新播放", Start: harness.StartOptions{ExtraOverlays: cfg}})
			c.Doc("断流重推", func(srv harness.Server) (any, error) {
				return mergeReplayRun(t, srv)
			})
		})
	}
}
