package hls

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestFMP4RestartCleanup 在同一秒里重开同一路流，验证旧定时器只删除旧批次留下的文件。
func TestFMP4RestartCleanup(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		te := newTestEnv(t, map[string]string{"hls.segDelay": "1"})
		start := func(stream string, frames int) *Recorder {
			rec := te.recorder(tupleOf("live", stream), te.option(), true)
			if !rec.AddTrack(fakeTrack{codec: media.CodecH264}) {
				t.Fatal("添加视频轨道失败")
			}
			rec.AddTrackCompleted()
			feedVideo(rec, 0, frames, 10, 100)
			return rec
		}
		old := start("restart", 95)
		old.Close()
		// 提取旧定时器，避免后面清理新批次时再次执行它。
		expire := te.timers.tasks[0].f
		te.timers.tasks = nil
		current := start("restart", 65)
		other := start("other", 65)
		if stopped {
			current.Close()
		}
		stale := te.streamDir("live", "restart") + "/2026-12-18/23/28-06_4.mp4"
		if !exists(stale) {
			t.Fatal("旧流专有切片未保留到延迟到期")
		}
		expire()
		if exists(stale) {
			t.Fatal("旧定时器没有清理仅属于旧流的切片")
		}
		checkFMP4Files(t, te, true)
		if !stopped {
			current.Close()
		}
		other.Close()
		te.timers.fireAll()
		checkFMP4Files(t, te, false)
	}
}

// checkFMP4Files 同时检查重名文件与另一条流，确认清理不会跨流或遗漏两份索引。
func checkFMP4Files(t *testing.T, te *testEnv, want bool) {
	t.Helper()
	for _, stream := range []string{"restart", "other"} {
		dir := te.streamDir("live", stream)
		for _, name := range []string{"dash.mpd", "init.mp4", "hls.fmp4.m3u8", "hls.fmp4_delay.m3u8", "2026-12-18/23/28-06_0.mp4"} {
			if exists(dir+"/"+name) != want {
				t.Errorf("%s/%s 存在状态应为 %t", stream, name, want)
			}
		}
	}
}
