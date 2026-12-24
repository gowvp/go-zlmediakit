package rtmpmedia

import (
	"bytes"
	"testing"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// TestRTPDerivedVideoSharesBody GB/PS输出沿用原编码帧，RTMP包体只保存不可变载荷分段；不改变冷首播策略。
func TestRTPDerivedVideoSharesBody(t *testing.T) {
	for _, codec := range []media.CodecID{media.CodecH264, media.CodecH265} {
		t.Run(codec.Name(), func(t *testing.T) {
			reg, registry := newMediaRegistry(testConfig())
			if registry == nil {
				t.Fatal("登记表未初始化")
			}
			info := testInfo("gb-derived")
			opt := media.ProtocolOption{EnableRTMP: true, RTMPDemand: false, MaxTrack: 1}
			m := media.NewMuxer(info.MediaTuple, opt, map[media.OutputKind]media.OutputFactory{media.OutputRTMP: reg.RTCOutput}, media.MuxerConfig{GopCache: 1, Sink: media.SinkConfig{UnreadyFrameCache: 100}}, media.MuxerEvents{})
			defer m.Close()
			m.SetOrigin(fakeOrigin{typ: media.OriginRTPPush})
			track, key, inter := finalBodyTrack(codec)
			if !m.Sink().AddTrack(track) {
				t.Fatal("轨道登记失败")
			}
			for i, nal := range [][]byte{key, inter, inter} {
				f := media.Frame{Codec: codec, DTS: uint64(i*40 + 1000), PTS: uint64(i*40 + 1000), Data: nal}
				if ok, err := m.Sink().InputFrame(f); !ok || err != nil {
					t.Fatalf("输入失败 %v %v", ok, err)
				}
			}
			s := reg.lookup(streamKey(info))
			if s == nil || s.bridgeParent != nil {
				t.Fatal("原生GB输出登记或冷订阅策略改变")
			}
			checkGBSegmentedReplay(t, s, codec, key)
		})
	}
}

// checkGBSegmentedReplay 校验GOP中真实IDR在连续消费者到来之前未物化。
func checkGBSegmentedReplay(t *testing.T, s *Stream, codec media.CodecID, key []byte) {
	t.Helper()
	sub := s.Subscribe()
	defer sub.Close()
	var got *rtmp.Packet
	for range sub.ReplayLen() {
		p := (<-sub.C()).Data
		if p.Type == rtmp.TypeVideo && p.IsVideoKeyFrame() {
			got = p
			break
		}
	}
	if got == nil {
		t.Fatal("未保存真实关键帧历史")
	}
	if got.Payload != nil {
		t.Fatal("派生视频提前物化")
	}
	if !bytes.Contains(got.PayloadBytes(), key) || len(got.PayloadBytes()) != got.PayloadLen() {
		t.Fatal("按需连续载荷改变原码")
	}
	if codec == media.CodecH265 && !bytes.Contains(got.PayloadBytes(), w.H265IDR()) {
		t.Fatal("H265原始IDR不一致")
	}
}
