package rtpsender

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// TestESSinkIndexed 仅发送一条基本流时，同编码的其他轨道不能使用同一个打包器。
func TestESSinkIndexed(t *testing.T) {
	s, err := newESSink(Args{SSRC: "4", OnlyAudio: true, AudioMTU: 600}, func([]*rtp.Packet) {})
	if err != nil {
		t.Fatal(err)
	}
	tr, err := media.NewG711Track(media.CodecG711A, nil)
	if err != nil {
		t.Fatal(err)
	}
	tr.SetIndex(192)
	if !s.AddTrack(tr) {
		t.Fatal("添加音频轨失败")
	}
	if s.InputFrame(media.Frame{Index: 193, Codec: media.CodecG711A, Data: make([]byte, 160)}) {
		t.Fatal("同编码的其他轨道混入了第一路")
	}
}
