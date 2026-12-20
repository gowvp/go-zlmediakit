package hls

import (
	"testing"
	"time"
)

// TestLoadSettings_Defaults 默认配置对应的设置，和官方 config.ini 的默认值一致。
func TestLoadSettings_Defaults(t *testing.T) {
	te := newTestEnv(t, nil)
	want := Settings{
		FMP4SegExt: ".mp4", SegDuration: 2, SegNumber: 3, SegRetain: 5, FileBufSize: 65536, DeleteDelay: 10 * time.Second,
	}
	if got := LoadSettings(te.Config.Snapshot()); got != want {
		t.Fatalf("默认设置 %+v，期望 %+v", got, want)
	}
}

// TestLoadSettings_Override 每一项都能被配置改掉，并且读的是对应的键。
func TestLoadSettings_Override(t *testing.T) {
	te := newTestEnv(t, map[string]string{
		"hls.fmp4SegExt": "m4s", "hls.segDur": "1.5", "hls.segNum": "7", "hls.segDelay": "2", "hls.segRetain": "9", "hls.segKeep": "1",
		"hls.fileBufSize": "0", "hls.deleteDelaySec": "0", "hls.fastRegister": "1", "hls.programDateTime": "1",
		"hls.broadcastRecordTs": "1", "general.enableVhost": "1",
	})
	want := Settings{
		FMP4SegExt: ".m4s", SegDuration: 1.5, SegNumber: 7, SegDelay: 2, SegRetain: 9, SegKeep: true, FileBufSize: 0, DeleteDelay: 0,
		FastRegister: true, ProgramDateTime: true, BroadcastRecordTs: true, EnableVhost: true,
	}
	if got := LoadSettings(te.Config.Snapshot()); got != want {
		t.Fatalf("设置 %+v，期望 %+v", got, want)
	}
}

// TestEnv_DefaultClockAndTimer 没有指定时钟和定时器时用真实的：时间接近当前，延迟任务会被执行。
func TestEnv_DefaultClockAndTimer(t *testing.T) {
	e := &Env{}
	if d := time.Since(e.now()); d < 0 || d > time.Minute {
		t.Fatalf("默认时钟应是当前时间：%v", d)
	}
	fired := make(chan struct{})
	e.afterFunc(time.Millisecond, func() { close(fired) })
	select {
	case <-fired:
	case <-time.After(waitLimit):
		t.Fatal("默认定时器没有执行任务")
	}
}
