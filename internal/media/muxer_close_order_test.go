package media

import (
	"slices"
	"sync"
	"testing"
)

// orderLog 按发生先后记录事件名，供关闭顺序的用例比较先后。
type orderLog struct {
	mu     sync.Mutex
	events []string
}

// add 追加一条事件。
func (l *orderLog) add(e string) {
	l.mu.Lock()
	l.events = append(l.events, e)
	l.mu.Unlock()
}

// index 返回事件第一次出现的位置，没有时返回 -1。
func (l *orderLog) index(e string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Index(l.events, e)
}

// markedOutput 是关闭时留下记号的假输出。
type markedOutput struct {
	fakeOutput
	log *orderLog
}

// Close 先留记号再按假输出的方式计数。
func (o *markedOutput) Close() {
	o.log.add("close:" + string(o.kind))
	o.fakeOutput.Close()
}

// TestMuxerCloseFinishesHLSFirst 复用器关闭时 hls 输出先收尾，直播容器（rtmp 等）随后才注销：
// 官方 MultiMediaSourceMuxer 析构时 hls 的最后一个切片先写出、此时才登记 hls 流，所以 hls 的注册通知排在其余流的注销通知之前。
// 顺序改反（先注销直播容器，再收尾 hls）时，hls 的收尾会落在其余流注销之后，on_stream_changed 的先后就错了。
func TestMuxerCloseFinishesHLSFirst(t *testing.T) {
	log := &orderLog{}
	r := newRig(t, allOptions(), nil)
	factories := map[OutputKind]OutputFactory{
		OutputHLS: func(_ MediaTuple, o ProtocolOption) Output {
			return &markedOutput{fakeOutput: fakeOutput{kind: OutputHLS, opt: o, log: &callLog{}}, log: log}
		},
	}
	opt := ProtocolOption{EnableHLS: true, MaxTrack: 2}
	m := NewMuxer(r.m.Tuple(), opt, factories, r.m.cfg, MuxerEvents{})
	reg := newTestRegistry(false, 0)
	reg.Changed.Subscribe(func(e ChangedEvent) {
		if !e.Regist {
			log.add("unregister:" + e.Source.Schema())
		}
	})
	src := newTestSource(SchemaRTMP, m.Tuple().Stream)
	if err := reg.Register(src); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.live = map[OutputKind]*Source{OutputRTMP: src}
	m.mu.Unlock()
	m.Close()
	hls, unreg := log.index("close:"+string(OutputHLS)), log.index("unregister:"+SchemaRTMP)
	if hls < 0 || unreg < 0 || hls > unreg {
		t.Fatalf("hls 收尾位置 %d，直播容器注销位置 %d；事件 %v，期望 hls 先收尾", hls, unreg, log.events)
	}
}
