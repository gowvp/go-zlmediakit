package hls

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestDASHExt 用真实切片器检查配置，后缀不能改变父目录或覆盖同流的 TS 文件。
func TestDASHExt(t *testing.T) {
	for ext, want := range map[string]string{"": ".mp4", "m4s": ".m4s", ".m4s": ".m4s", "../x": ".mp4", "a\\b": ".mp4", ".ts": ".mp4", "a?b": ".mp4", strings.Repeat("a", 256): ".mp4"} {
		te := newTestEnv(t, map[string]string{"hls.fmp4SegExt": ext})
		rec := te.recorder(tupleOf("live", "stream"), te.option(), true)
		rec.mk.inputData([]byte{1}, 0, true)
		if !strings.HasSuffix(rec.mk.lastFileName, "_0"+want) {
			t.Errorf("配置 %q 生成了 %q", ext, rec.mk.lastFileName)
		}
		rec.Close()
	}
}

// TestDASHWindow 人工控制切片和时间，覆盖延迟窗口、过期片、时间回退和收尾的精确边界。
func TestDASHWindow(t *testing.T) {
	te := newTestEnv(t, map[string]string{"hls.segNum": "2", "hls.segDelay": "1", "hls.segDur": "1"})
	rec := te.recorder(tupleOf("live", "window"), te.option(), true)
	file := te.streamDir("live", "window") + "/dash.mpd"
	if exists(file) {
		t.Fatal("没写分片就发布了清单")
	}
	for i := range 5 {
		rec.mk.inputData([]byte{1, 2, 3, 4}, uint64(i*1000), true)
		rec.mk.inputData([]byte{5}, uint64(i*1000+900), false)
		te.clock.advance(time.Second)
	}
	live := readText(t, file)
	for _, want := range []string{`type="dynamic"`, `timeShiftBufferDepth="PT2.500S"`, `suggestedPresentationDelay="PT1.000S"`, `minimumUpdatePeriod="PT1.000S"`, `bandwidth="40"`, `<S t="1900" d="1000"/>`, `<S t="2900" d="1000"/>`, "_2.mp4", "_3.mp4"} {
		if !strings.Contains(live, want) {
			t.Errorf("缺少 %s，实际清单 %s", want, live)
		}
	}
	if strings.Count(live, "<SegmentURL") != 2 {
		t.Fatal(live)
	}
	rec.mk.inputData([]byte{1}, 10, false)
	rec.Close()
	final := readText(t, file)
	if !strings.Contains(final, `type="static" mediaPresentationDuration="PT1.100S"`) || strings.Contains(final, "publishTime") {
		t.Fatal(final)
	}
	te.timers.fireAll()
	if exists(te.streamDir("live", "window")) {
		t.Fatal("关流后仍残留目录")
	}
}

// TestDASHWait 验证首片等待、取消和清空后的唤醒。多名读者必须同时看到 MPD，不能误读 m3u8。
func TestDASHWait(t *testing.T) {
	te := newTestEnv(t, nil)
	rec := te.recorder(tupleOf("live", "s"), te.option(), true)
	defer rec.Close()
	m := rec.media
	m.SetIndex("playlist")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, ok := m.WaitDASH(ctx); ok || got != "" {
		t.Fatalf("取消后读到 %s", got)
	}
	for _, want := range []string{"first", "second", ""} {
		m.setDASH("")
		ctx, stop := context.WithTimeout(t.Context(), waitLimit)
		results := make(chan waitResult, 4)
		for range cap(results) {
			go func() {
				text, ok := m.WaitDASH(ctx)
				results <- waitResult{text, ok}
			}()
		}
		if want != "" {
			m.setDASH(want)
		} else {
			rec.Close()
		}
		for range cap(results) {
			got := <-results
			if got.text != want || got.ok != (want != "") || ctx.Err() != nil {
				stop()
				t.Fatalf("等到 %+v，预期 %s", got, want)
			}
		}
		stop()
	}
}

// TestDASHRefresh 模拟片内连续到帧，检查内存刷新限速、时间原点校正以及磁盘写入边界。
func TestDASHRefresh(t *testing.T) {
	te := newTestEnv(t, nil)
	rec := te.recorder(tupleOf("live", "refresh"), te.option(), true)
	defer rec.Close()
	rec.mk.inputData([]byte{1}, 0, true)
	rec.mk.inputData([]byte{2}, 1900, false)
	rec.mk.inputData([]byte{3}, 2000, true)
	file := te.streamDir("live", "refresh") + "/dash.mpd"
	disk := readText(t, file)
	if disk != rec.media.DASH() || !strings.Contains(disk, `mimeType="audio/mp4"`) {
		t.Fatal(disk)
	}
	start := rec.mk.dash.start
	te.clock.advance(499 * time.Millisecond)
	rec.mk.inputData([]byte{4}, 2200, false)
	if rec.media.DASH() != disk {
		t.Fatal("提前刷新")
	}
	te.clock.advance(time.Millisecond)
	rec.mk.inputData([]byte{5}, 2300, false)
	if rec.media.DASH() == disk || disk != readText(t, file) || rec.mk.dash.start != start+125 {
		t.Fatal("刷新时间或落盘错误")
	}
	rec.dropStale()
	if rec.media.DASH() != "" || exists(file) {
		t.Fatal("按需清理后仍可读取旧清单")
	}
}

// TestDASHCodecs 检查播放器按编码描述选择解码器时需要的档次、层级及缺失配置时的默认值。
func TestDASHCodecs(t *testing.T) {
	for codec, want := range map[media.CodecID]string{media.CodecH264: "avc1.4d001f", media.CodecH265: "hvc1.1.6.L120.B0", media.CodecAAC: "mp4a.40.2", media.CodecAV1: "av01.0.01M.08", media.CodecVP8: "vp8", media.CodecVP9: "vp9", media.CodecOpus: "opus", media.CodecMP3: "mp4a.6b", media.CodecG711A: "pcma", media.CodecG711U: "pcmu", media.CodecInvalid: ""} {
		if got := dashCodec(fakeTrack{codec: codec}); got != want {
			t.Errorf("编码 %v 得到 %q，预期 %q", codec, got, want)
		}
	}
	if got := dashHEVC([]byte{1, 0x61, 0x60, 0, 0, 0, 0xb0, 0, 0, 0, 0, 0, 120}); got != "hvc1.A1.6.H120.B" {
		t.Fatal(got)
	}
	if got := dashHEVC(make([]byte, 13)); got != "hvc1.0.0.L0.0" {
		t.Fatal(got)
	}
}
