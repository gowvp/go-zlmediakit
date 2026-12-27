package hls

import (
	"path/filepath"
	"testing"
)

// TestConfigSegmentBuffer 通过配置设置缓冲大小，直接看切片关闭前后的文件内容。
// 两轮用相同的短数据，避免大块写入绕过缓冲区。
func TestConfigSegmentBuffer(t *testing.T) {
	for _, tc := range []struct{ size, before string }{{"0", "hello"}, {"4096", ""}} {
		te := newTestEnv(t, map[string]string{"hls.fileBufSize": tc.size})
		f := newTestFileSink(t, te, LoadSettings(te.Config.Snapshot()), "")
		path := te.streamDir("live", "s") + "/" + f.openSegment(0)
		f.writeSegment([]byte("hello"))
		if got := readText(t, path); got != tc.before {
			t.Errorf("缓冲大小 %s，关闭前实际 %q，期望 %q", tc.size, got, tc.before)
		}
		f.closeFile()
		if got := readText(t, path); got != "hello" {
			t.Errorf("缓冲大小 %s，收尾内容 %q", tc.size, got)
		}
	}
}

// TestConfigHLSStorage 用同一套配置创建两路录制，改根目录和按需开关后分别核对新旧流。
// 每路输入三十帧，触发清理时检查真实索引，避免只验证路径计算或选项。
func TestConfigHLSStorage(t *testing.T) {
	te := newTestEnv(t, map[string]string{"protocol.hls_save_path": "./first", "protocol.hls_demand": "0"})
	first := te.newRecorderFor(t, "live", "a", te.option())
	defer first.Close()
	next := map[string]string{"protocol.hls_save_path": "./second", "protocol.hls_demand": "1"}
	if n, err := te.Config.Update(next, nil, filepath.Join(t.TempDir(), "config.ini")); err != nil || n != len(next) {
		t.Fatal(n, err)
	}
	second := te.newRecorderFor(t, "live", "b", te.option())
	defer second.Close()
	for _, rec := range []*Recorder{first, second} {
		feedVideo(rec, 0, 30, 10, 100)
		rec.onReaderChanged(0)
	}
	a, b := te.root+"/first/live/a/hls.m3u8", te.root+"/second/live/b/hls.m3u8"
	if len(segmentNames(readText(t, a))) == 0 || len(segmentNames(readText(t, b))) == 0 {
		t.Fatal("两个目录都应该有切片索引")
	}
	first.InputFrame(h264Frame(nalP, 3000))
	second.InputFrame(h264Frame(nalP, 3000))
	if !exists(a) || exists(b) || second.IsEnabled() {
		t.Fatal("清理无人观看的第二路时应保留第一路")
	}
	second.onReaderChanged(1)
	if !second.InputFrame(h264Frame(nalIDR, 4000)) {
		t.Fatal("有人接入后应继续写入")
	}
}
