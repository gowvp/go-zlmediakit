package hlsplayer

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestTSToSink_feed 用官方样例 TS 解出 RTMP 视频包。
func TestTSToSink_feed(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "hls", "testdata", "oracle_h264_seg0.ts"))
	if err != nil {
		t.Fatal(err)
	}
	sink := &proxySink{}
	d := newTSToSink(sink)
	if err := d.feed(data); err != nil {
		t.Fatal(err)
	}
	if sink.videos() == 0 {
		t.Fatal("没有视频包")
	}
	sink.err = errors.New("测试写入失败")
	if err := newTSToSink(sink).feed(data); !errors.Is(err, sink.err) {
		t.Fatalf("未返回下游写入错误 %v", err)
	}
}

// TestBumpSegFail 官方在超过 maxSegmentFailCount 次切片失败后 teardown。
func TestBumpSegFail(t *testing.T) {
	p := NewHLSPuller("http://x", nil)
	for range maxSegmentFailCount {
		if p.bumpSegFail() {
			t.Fatal("不应提前 teardown")
		}
	}
	if !p.bumpSegFail() {
		t.Fatal("应触发 teardown")
	}
}
