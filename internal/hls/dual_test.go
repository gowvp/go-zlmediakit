package hls

import (
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// 确保两种封装的播放入口相互独立：protocol.enable_hls_fmp4=1 时录制器的真实输出。官方版会同时有 hls.m3u8（TS）和 hls.fmp4.m3u8（fMP4）。
func TestDualIndexes(t *testing.T) {
	for _, flag := range []string{"0", "1"} {
		te := newTestEnv(t, map[string]string{"protocol.enable_hls_fmp4": flag})
		rec := te.newRecorderFor(t, "live", "s", te.option())
		feedVideo(rec, 0, 70, 10, 100)
		index := rec.media.Index()
		if len(segmentNames(index)) == 0 || strings.Contains(index, "EXT-X-MAP") || strings.Contains(index, "VERSION:7") {
			t.Errorf("enable_hls_fmp4=%s 时 TS 索引被改坏：%s", flag, index)
		}
		rec.Close()
	}
}

// TestDualIndexesAudioAhead 模拟音频先到、视频合帧后到，防止音频让切片时钟反复回退。
func TestDualIndexesAudioAhead(t *testing.T) {
	te := newTestEnv(t, nil)
	rec := te.recorder(tupleOf("live", "s"), te.option(), true)
	defer rec.Close()
	if !rec.AddTrack(fakeTrack{codec: media.CodecH264}) || !rec.AddTrack(fakeTrack{codec: media.CodecAAC}) {
		t.Fatal("添加轨道失败")
	}
	rec.AddTrackCompleted()
	for i := range 70 {
		stamp := uint64(i) * 100
		rec.InputFrame(aacFrame(stamp+30, 7))
		if i%10 == 0 {
			rec.InputFrame(h264Frame(nalIDR, stamp))
		} else {
			rec.InputFrame(h264Frame(nalP, stamp))
		}
	}
	if !strings.Contains(rec.media.Index(), "#EXT-X-MAP") {
		t.Fatalf("未生成索引，当前时间 %d 起始时间 %d", rec.mk.lastTimestamp, rec.mk.lastSegTimestamp)
	}
}

// TestFMP4HourlyIndex 单独取走一个小时的录制目录也要能播，不能依赖上层流目录的初始化段。
func TestFMP4HourlyIndex(t *testing.T) {
	te := newTestEnv(t, map[string]string{"hls.segNum": "0"})
	rec := te.recorder(tupleOf("live", "s"), te.option(), true)
	if !rec.AddTrack(fakeTrack{codec: media.CodecH264}) {
		t.Fatal("添加视频轨道失败")
	}
	rec.AddTrackCompleted()
	feedVideo(rec, 0, 35, 10, 100)
	rec.Close()
	dir := te.streamDir("live", "s")
	hour := dir + "/2026-12-18/23/"
	index := readText(t, hour+"vod.fmp4.m3u8")
	if !strings.Contains(index, `#EXT-X-MAP:URI="init.mp4"`) || readText(t, hour+"init.mp4") != readText(t, dir+"/init.mp4") {
		t.Fatal("小时索引没有引用本目录的初始化段")
	}
}

// TestFMP4AudioAfterIDR 首个关键帧还在等待视频合帧时，先到的音频已经属于第一片，不能静默丢弃。
func TestFMP4AudioAfterIDR(t *testing.T) {
	te := newTestEnv(t, nil)
	rec := te.recorder(tupleOf("live", "gb"), te.option(), true)
	defer rec.Close()
	if !rec.AddTrack(fakeTrack{codec: media.CodecH264}) || !rec.AddTrack(fakeTrack{codec: media.CodecAAC}) {
		t.Fatal("添加轨道失败")
	}
	rec.AddTrackCompleted()
	if rec.InputFrame(aacFrame(10, 7)) {
		t.Fatal("首个关键帧之前的音频不应写入")
	}
	rec.InputFrame(h264Frame(nalIDR, 100))
	rec.InputFrame(aacFrame(121, 7))
	if rec.mk.lastFileName == "" || rec.mk.lastTimestamp != 100 {
		t.Fatalf("第一片没有从关键帧开始接收音频，文件 %q，时间 %d", rec.mk.lastFileName, rec.mk.lastTimestamp)
	}
}
