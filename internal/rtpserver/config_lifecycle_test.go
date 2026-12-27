package rtpserver

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
	"github.com/gowvp/go-zlmediakit/internal/ring"
)

// TestConfigPortPool 只给收流服务两对端口，实际绑定、耗尽、释放和再分配都走管理器。
// 从测试台的空闲端口块取范围，避免把碰巧空闲的默认端口当成配置生效。
func TestConfigPortPool(t *testing.T) {
	p, err := harness.AllocatePorts()
	if err != nil {
		t.Fatal(err)
	}
	lo := p.RTPProxyRangeStart
	m := newMgr(t, nil, map[string]string{"rtp_proxy.port_range": fmt.Sprintf("%d-%d", lo, lo+4)})
	first := open(t, m, Params{})
	second, third := testTuple, testTuple
	second.Stream, third.Stream = "second", "third"
	next := open(t, m, Params{Tuple: second})
	pair := []uint16{first, next}
	slices.Sort(pair)
	if !slices.Equal(pair, []uint16{uint16(lo), uint16(lo + 2)}) {
		t.Fatalf("端口不在配置范围内 %v", pair)
	}
	if _, err := m.Open(Params{LocalIP: loopback, Tuple: third}); !errors.Is(err, ErrNoPort) {
		t.Fatalf("端口池耗尽却得到 %v", err)
	}
	if !m.Close(testTuple) || open(t, m, Params{Tuple: third}) != first {
		t.Fatal("收流端口未回收")
	}
}

// TestConfigReaderEvent 使用真实通知出口，开关分别为 0 和 1 时只有后者能收到零观众事件。
func TestConfigReaderEvent(t *testing.T) {
	for _, flag := range []string{"0", "1"} {
		env := newTestEnv(t, nil, map[string]string{"general.broadcast_player_count_changed": flag})
		var counts []int
		events := media.MuxerEvents{PlayerCountChanged: func(_ media.MediaTuple, n int) { counts = append(counts, n) }}
		m := media.NewMuxer(testTuple, media.NewProtocolOption(env.Config.Snapshot()), nil, env.muxerConfig(), events)
		m.OnReaderChanged(nil, 0)
		m.Close()
		if flag == "0" && len(counts) != 0 || flag == "1" && !slices.Equal(counts, []int{0}) {
			t.Fatalf("开关 %s 实收 %v", flag, counts)
		}
	}
}

// configSink 使用国标收流加载的等待参数和可控时钟，最多加入音视频各一轨。
func configSink(t *testing.T, values map[string]string, clk *fakeClock, h media.SinkHandler, codecs ...media.CodecID) *media.Sink {
	t.Helper()
	env := newTestEnv(t, nil, values)
	cfg := env.muxerConfig().Sink
	cfg.EnableAudio = media.NewProtocolOption(env.Config.Snapshot()).EnableAudio
	s := media.NewSink(cfg, h, clk.now)
	s.SetMuteAudio(false)
	for _, id := range codecs {
		tr, err := env.factory().NewTrack(id, media.TrackParams{}, clk.now)
		if err != nil {
			t.Fatal(err)
		}
		if !s.AddTrack(tr) {
			t.Fatalf("轨道 %v 被拒绝", id)
		}
	}
	return s
}

// TestConfigTrackWait 等待补轨和等待无数据轨道各测边界前、等于和超出一毫秒，防止只读参数就通过。
func TestConfigTrackWait(t *testing.T) {
	for _, key := range []string{"general.wait_add_track_ms", "general.wait_track_ready_ms", "general.wait_audio_track_data_ms"} {
		clk := &fakeClock{t: time.Unix(100, 0)}
		codecs := []media.CodecID{media.CodecG711A}
		if key != "general.wait_add_track_ms" {
			codecs = append(codecs, media.CodecH264)
		}
		s := configSink(t, map[string]string{key: "100"}, clk, media.SinkHandler{}, codecs...)
		clk.advance(98 * time.Millisecond)
		for _, ms := range []int{99, 100, 101} {
			clk.advance(time.Millisecond)
			f := media.Frame{Codec: media.CodecG711A, Data: make([]byte, 160), DTS: uint64(ms)}
			if key == "general.wait_audio_track_data_ms" {
				f = media.Frame{Codec: media.CodecH264, Data: []byte{0x41, 0x9a}, DTS: uint64(ms)}
			}
			if _, err := s.InputFrame(f); err != nil {
				t.Fatal(err)
			}
			observed := s.AllTrackReady()
			if key == "general.wait_audio_track_data_ms" {
				observed = len(s.Tracks(false)) == 1
			}
			if observed != (ms > 100) {
				t.Fatalf("%s 在 %d 毫秒触发=%t", key, ms, observed)
			}
		}
	}
}

// TestConfigUnreadyFrames 延迟视频就绪，五个音频帧后触发超时，比较两档缓存实际补发的时间戳。
func TestConfigUnreadyFrames(t *testing.T) {
	for _, tc := range []struct {
		limit string
		want  []uint64
	}{{"3", []uint64{5}}, {"4", []uint64{1, 2, 3, 4, 5}}} {
		clk := &fakeClock{t: time.Unix(100, 0)}
		var got []uint64
		h := media.SinkHandler{OnFrame: func(f media.Frame) { got = append(got, f.DTS) }}
		s := configSink(t, map[string]string{"general.unready_frame_cache": tc.limit, "general.wait_track_ready_ms": "100"}, clk, h, media.CodecG711A, media.CodecH264)
		for i := 1; i <= 5; i++ {
			if i == 5 {
				clk.advance(101 * time.Millisecond)
			}
			if _, err := s.InputFrame(media.Frame{Codec: media.CodecG711A, Data: make([]byte, 160), DTS: uint64(i)}); err != nil {
				t.Fatal(err)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Fatalf("缓存 %s，实际 %v，期望 %v", tc.limit, got, tc.want)
		}
	}
}

// TestConfigFrameHistory 在四个完整 GOP 写入后接入新读者，检查从哪个关键帧开始回放。
// 同一条流分别按保留一组和四组配置创建，不直接读取环的内部状态。
func TestConfigFrameHistory(t *testing.T) {
	for _, tc := range []struct {
		keep  string
		first uint64
	}{{"1", 3000}, {"4", 0}} {
		env := newTestEnv(t, nil, map[string]string{"rtp_proxy.gop_cache": tc.keep})
		m := media.NewMuxer(testTuple, media.ProtocolOption{MaxTrack: 1}, nil, env.muxerConfig(), media.MuxerEvents{})
		defer m.Close()
		m.EnsureFrameRing()
		if !m.Sink().AddTrack(media.NewH264Track(w.H264SPS(), w.H264PPS(), nil)) {
			t.Fatal("不能创建 H264 轨道")
		}
		for i := range 4 {
			dts := uint64(i * 1000)
			for _, data := range [][]byte{w.H264Key(), w.H264Inter()} {
				if ok, err := m.Sink().InputFrame(media.Frame{Codec: media.CodecH264, DTS: dts, Data: data[9:]}); err != nil || !ok {
					t.Fatal(ok, err)
				}
				dts += 40
			}
		}
		sub := m.Subscribe(ring.SubOptions{})
		defer sub.Close()
		select {
		case item, ok := <-sub.C():
			if !ok || !item.Key || item.Data.Value().DTS != tc.first {
				t.Fatalf("缓存 %s 组时首个关键帧应为 %d 毫秒，实收 %v", tc.keep, tc.first, item)
			}
		case <-time.After(waitLimit):
			t.Fatal("未收到缓存关键帧")
		}
	}
}

// psFrameCapture 沿用收流对象的轨道处理，只截取 PS 解复用的直接输出，防止下游再次合并。
type psFrameCapture struct {
	*Process
	frames [][]byte
}

// InputFrame 保存每次回调的帧边界，既检查载荷也检查输出次数。
func (c *psFrameCapture) InputFrame(f media.Frame) bool {
	c.frames = append(c.frames, f.Data)
	return true
}

// TestConfigPSMerge 同一时间戳下输入带起始码和不带起始码的两段视频，关闭合帧时应分两次输出。
func TestConfigPSMerge(t *testing.T) {
	for _, flag := range []string{"0", "1"} {
		env := newTestEnv(t, nil, map[string]string{"rtp_proxy.merge_frame": flag})
		sink := &psFrameCapture{Process: newProcess(env, testTuple, TrackAll)}
		defer sink.Close()
		d := newPSDecoder(sink, env.factory(), loadProcessConfig(env.Config).mergeFrame, &sink.psHistory)
		first, second := []byte{0, 0, 1, 0x41, 0x9a}, []byte{0x62, 0x80}
		for _, part := range [][]byte{first, second} {
			d.onPacket(mpegps.Packet{Stream: 0xe0, CodecID: mpegps.StreamH264, Data: part})
		}
		d.flush()
		want := [][]byte{first, second}
		if flag == "1" {
			want = [][]byte{bytes.Join(want, nil)}
		}
		if !slices.EqualFunc(sink.frames, want, bytes.Equal) {
			t.Fatalf("合帧 %s，实收 %x，期望 %x", flag, sink.frames, want)
		}
	}
}
