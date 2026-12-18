package rtpserver

import (
	"slices"
	"sync/atomic"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// fakeHLSOutput 是顶替 HLS 输出的假输出：记下 Muxer 交给它的 Muxer，观看人数和是否需要数据可以手动设置。
type fakeHLSOutput struct {
	readers  atomic.Int32
	disabled atomic.Bool
	attached atomic.Pointer[media.Muxer]
}

// AddTrack 接受所有轨道。
func (o *fakeHLSOutput) AddTrack(media.Track) bool { return true }

// AddTrackCompleted 什么也不做。
func (o *fakeHLSOutput) AddTrackCompleted() {}

// InputFrame 接受所有帧。
func (o *fakeHLSOutput) InputFrame(media.Frame) bool { return true }

// ResetTracks 什么也不做。
func (o *fakeHLSOutput) ResetTracks() {}

// ReaderCount 返回设置的观看人数。
func (o *fakeHLSOutput) ReaderCount() int { return int(o.readers.Load()) }

// IsEnabled 返回是否需要数据。
func (o *fakeHLSOutput) IsEnabled() bool { return !o.disabled.Load() }

// Close 什么也不做。
func (o *fakeHLSOutput) Close() {}

// AttachMuxer 记下所在的 Muxer。
func (o *fakeHLSOutput) AttachMuxer(m *media.Muxer) { o.attached.Store(m) }

// newHLSEnv 创建带假 HLS 输出的环境，返回环境和那个假输出。
func newHLSEnv(t *testing.T, h *fakeHooks, kv map[string]string) (*Env, *fakeHLSOutput) {
	t.Helper()
	env := newTestEnv(t, h, kv)
	out := &fakeHLSOutput{}
	env.Outputs = map[media.OutputKind]media.OutputFactory{
		media.OutputHLS: func(media.MediaTuple, media.ProtocolOption) media.Output { return out },
	}
	return env, out
}

// TestProcessHLSRegistersItself 接了 HLS 输出时，推流对象不替它登记 hls 流（HLS 输出写出第一份 m3u8 后自己登记），
// 其余协议照常登记；HLS 输出拿到所在的 Muxer。
func TestProcessHLSRegistersItself(t *testing.T) {
	env, out := newHLSEnv(t, &fakeHooks{}, nil)
	p := newProcess(env, testTuple, TrackAll)
	defer p.Close()
	if err := feed(p, true, psPackets(t, 5, 30)); err != nil {
		t.Fatal(err)
	}
	want := []string{"fmp4", "rtmp", "rtsp", "ts"}
	eventually(t, "流登记", func() bool { return slices.Equal(schemasOf(env), want) })
	if out.attached.Load() == nil || out.attached.Load().Origin() == nil {
		t.Fatal("HLS 输出应拿到 Muxer，Muxer 应带着来源")
	}
}

// TestProcessOriginThroughMuxer 各协议的流都通过来源汇总到同一个 Muxer：总人数含 HLS 的观看者，
// 录制状态取自 Muxer 的输出，某个协议的观看人数降到 0 时由 Muxer 判断无人观看并通知 Hook。
func TestProcessOriginThroughMuxer(t *testing.T) {
	h := &fakeHooks{}
	env, out := newHLSEnv(t, h, map[string]string{"general.streamNoneReaderDelayMS": "20"})
	p := newProcess(env, testTuple, TrackAll)
	defer p.Close()
	if err := feed(p, true, psPackets(t, 5, 30)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "流登记", func() bool { return len(schemasOf(env)) == 4 })
	src := env.Registry.Find("rtmp", media.DefaultVhost, "rtp", "live")
	out.readers.Store(2)
	if src.TotalReaderCount() != 2 {
		t.Fatalf("总人数应包含 HLS 的观看者：%d", src.TotalReaderCount())
	}
	if !src.IsRecording(media.RecordHLS) || src.IsRecording(media.RecordMP4) {
		t.Fatal("HLS 输出存在、MP4 录制没开")
	}
	out.readers.Store(0)
	src.AddReader()
	src.RemoveReader()
	eventually(t, "无人观看通知", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.noneReaders > 0
	})
}

// TestOriginBeforeAuth 鉴权放行之前还没有 Muxer：来源上的查询都返回空值，人数变化被忽略，不会 panic。
func TestOriginBeforeAuth(t *testing.T) {
	env := newTestEnv(t, &fakeHooks{}, nil)
	p := newProcess(env, testTuple, TrackAll)
	defer p.Close()
	o := &origin{p: p}
	o.OnReaderChanged(nil, 0)
	if o.TotalReaders() != 0 || o.IsRecording(media.RecordHLS) || o.IsRecording(media.RecordMP4) || o.Tracks(true) != nil {
		t.Fatal("没有 Muxer 时应返回空值")
	}
}

// TestProcessDropsWhenNobodyWatches 流已经建立、有输出但没人要数据时，之后的包直接丢弃，不解码也就不会登记流。
func TestProcessDropsWhenNobodyWatches(t *testing.T) {
	env, out := newHLSEnv(t, &fakeHooks{}, nil)
	out.disabled.Store(true)
	p := newProcess(env, testTuple, TrackAll)
	defer p.Close()
	pkts := psPackets(t, 6, 30)
	if err := p.InputRTP(true, testSock, pkts[0]); err != nil {
		t.Fatal(err)
	}
	eventually(t, "鉴权放行", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.muxer != nil
	})
	if err := feed(p, true, pkts[1:]); err != nil {
		t.Fatal(err)
	}
	if got := schemasOf(env); len(got) != 0 {
		t.Fatalf("没人观看时数据应被丢弃，不该登记流：%v", got)
	}
}
