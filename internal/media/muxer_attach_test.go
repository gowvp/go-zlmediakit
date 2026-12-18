package media

import (
	"sync/atomic"
	"testing"
)

// attacherOutput 是需要回头找 Muxer 的假输出：Muxer 创建它之后会把自己交给它。
type attacherOutput struct {
	fakeOutput
	attached atomic.Pointer[Muxer]
}

// AttachMuxer 记下所在的 Muxer。
func (o *attacherOutput) AttachMuxer(m *Muxer) { o.attached.Store(m) }

// TestMuxerAttachesOutput 实现了 MuxerAttacher 的输出，创建后马上拿到所在的 Muxer；没实现的输出不受影响。
func TestMuxerAttachesOutput(t *testing.T) {
	r := newRig(t, ProtocolOption{EnableHLS: true, EnableRTMP: true, MaxTrack: 2}, nil)
	var hlsOut *attacherOutput
	factories := map[OutputKind]OutputFactory{
		OutputHLS:  func(MediaTuple, ProtocolOption) Output { hlsOut = &attacherOutput{}; return hlsOut },
		OutputRTMP: r.factory[OutputRTMP],
	}
	m := NewMuxer(r.m.Tuple(), ProtocolOption{EnableHLS: true, EnableRTMP: true, MaxTrack: 2}, factories, r.m.cfg, MuxerEvents{})
	if hlsOut == nil || hlsOut.attached.Load() != m {
		t.Fatalf("输出应拿到创建它的 Muxer：%v", hlsOut)
	}
	if !m.IsRecording(OutputRTMP) {
		t.Fatal("没实现 MuxerAttacher 的输出照常创建")
	}
}

// TestMuxerOrigin 流的来源可以设置和读回，没设置时为空。
func TestMuxerOrigin(t *testing.T) {
	r := newRig(t, allOptions(), nil)
	if r.m.Origin() != nil {
		t.Fatal("没设置来源时应为 nil")
	}
	o := &gateOrigin{}
	r.m.SetOrigin(o)
	if r.m.Origin() != o {
		t.Fatalf("读回的来源 %v", r.m.Origin())
	}
}

// TestMuxerHasOutputs 至少创建了一路输出才算有输出：开关全开但没有工厂、有工厂但开关全关，都是没有。
func TestMuxerHasOutputs(t *testing.T) {
	r := newRig(t, allOptions(), nil)
	if !r.m.HasOutputs() {
		t.Fatal("开关全开且有工厂，应有输出")
	}
	noFactory := NewMuxer(r.m.Tuple(), allOptions(), map[OutputKind]OutputFactory{}, r.m.cfg, MuxerEvents{})
	if noFactory.HasOutputs() {
		t.Error("没有工厂时不该有输出")
	}
	allOff := NewMuxer(r.m.Tuple(), ProtocolOption{MaxTrack: 2}, r.factory, r.m.cfg, MuxerEvents{})
	if allOff.HasOutputs() {
		t.Error("开关全关时不该有输出")
	}
}

// TestSourceAttachment 流上可以挂一份协议私有的数据，没挂过时为空，重复挂以最后一次为准。
func TestSourceAttachment(t *testing.T) {
	src := NewSource("hls", MediaTuple{Vhost: DefaultVhost, App: "live", Stream: "s"}, false, nil)
	if src.Attachment() != nil {
		t.Fatal("没挂过应为 nil")
	}
	src.SetAttachment("a")
	src.SetAttachment("b")
	if src.Attachment() != "b" {
		t.Fatalf("附件 %v", src.Attachment())
	}
}
