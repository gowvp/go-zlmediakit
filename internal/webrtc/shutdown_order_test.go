package webrtc

import (
	"slices"
	"sync"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// shutdownLog 按发生先后记录关闭过程里的事件。
type shutdownLog struct {
	mu     sync.Mutex
	events []string
}

// add 追加一条事件。
func (l *shutdownLog) add(e string) {
	l.mu.Lock()
	l.events = append(l.events, e)
	l.mu.Unlock()
}

// index 返回事件第一次出现的位置，没有时返回 -1。
func (l *shutdownLog) index(e string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Index(l.events, e)
}

// closeMarkOutput 是关闭时留下记号的假 hls 输出，其余方法什么也不做。
type closeMarkOutput struct{ log *shutdownLog }

// AddTrack 接受所有轨道。
func (o *closeMarkOutput) AddTrack(media.Track) bool { return true }

// AddTrackCompleted 无事可做。
func (o *closeMarkOutput) AddTrackCompleted() {}

// InputFrame 不处理帧。
func (o *closeMarkOutput) InputFrame(media.Frame) bool { return false }

// ResetTracks 无事可做。
func (o *closeMarkOutput) ResetTracks() {}

// ReaderCount 没有观看者。
func (o *closeMarkOutput) ReaderCount() int { return 0 }

// IsEnabled 始终启用。
func (o *closeMarkOutput) IsEnabled() bool { return true }

// Close 留下 hls 收尾的记号。
func (o *closeMarkOutput) Close() { o.log.add("hls-closed") }

// TestPublisherShutdownClosesMuxerFirst 会话结束时先关复用器（hls 先收尾登记），再注销本次登记的各协议流，
// 顺序和官方析构一致：on_stream_changed 里 hls 的注册通知排在 rtsp 等流的注销通知之前。
// 顺序改反（先注销再关复用器）时，hls 的收尾落在 rtsp 注销之后，这个用例就会失败。
func TestPublisherShutdownClosesMuxerFirst(t *testing.T) {
	log := &shutdownLog{}
	tuple := media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: "shutdown-order"}
	factories := map[media.OutputKind]media.OutputFactory{
		media.OutputHLS: func(media.MediaTuple, media.ProtocolOption) media.Output { return &closeMarkOutput{log: log} },
	}
	reg := media.NewRegistry(nil)
	reg.Changed.Subscribe(func(e media.ChangedEvent) {
		if !e.Regist {
			log.add("unregistered-" + e.Source.Schema())
		}
	})
	mux := media.NewMuxer(tuple, media.ProtocolOption{EnableHLS: true, MaxTrack: 2}, factories, media.MuxerConfig{}, media.MuxerEvents{})
	rtsp := media.NewSource(media.SchemaRTSP, tuple, false, nil)
	if err := reg.Register(rtsp); err != nil {
		t.Fatal(err)
	}
	pub := &publisher{mux: mux, sources: []*media.Source{rtsp}}
	pub.shutdown()
	hls, unreg := log.index("hls-closed"), log.index("unregistered-"+media.SchemaRTSP)
	if hls < 0 || unreg < 0 || hls > unreg {
		t.Fatalf("hls 收尾位置 %d，rtsp 注销位置 %d；事件 %v，期望先关复用器", hls, unreg, log.events)
	}
}
