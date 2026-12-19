package media

import (
	"errors"
	"testing"
	"time"
)

// TestFactoryBuiltinCodecs 内置编码都能创建出空轨道，类型与编码对得上；其余编码返回 ErrUnsupportedCodec。
func TestFactoryBuiltinCodecs(t *testing.T) {
	f := NewFactory()
	for _, c := range []CodecID{CodecH264, CodecH265, CodecAAC, CodecG711A, CodecG711U, CodecOpus, CodecJPEG, CodecL16, CodecMP2A, CodecMP2V} {
		if !f.Registered(c) {
			t.Fatalf("%s 应已登记", c.Name())
		}
		tr, err := f.NewTrack(c, TrackParams{}, nil)
		if err != nil || tr.Codec() != c {
			t.Fatalf("%s: tr=%v err=%v", c.Name(), tr, err)
		}
	}
	for _, c := range []CodecID{CodecInvalid, CodecID(99)} {
		if f.Registered(c) {
			t.Fatalf("%d 不应登记", c)
		}
		if _, err := f.NewTrack(c, TrackParams{}, nil); !errors.Is(err, ErrUnsupportedCodec) {
			t.Fatalf("%d: err = %v", c, err)
		}
	}
}

// TestFactoryRegister 登记自定义工厂后能创建；重复登记覆盖旧的；工厂返回的错误原样返回。
func TestFactoryRegister(t *testing.T) {
	f := NewFactory()
	boom := errors.New("boom")
	f.Register(CodecJPEG, func(TrackParams, func() time.Time) (Track, error) { return nil, boom })
	if _, err := f.NewTrack(CodecJPEG, TrackParams{}, nil); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	f.Register(CodecJPEG, func(TrackParams, func() time.Time) (Track, error) { return NewOpusTrack(nil), nil })
	if tr, err := f.NewTrack(CodecJPEG, TrackParams{}, nil); err != nil || tr.Codec() != CodecOpus {
		t.Fatalf("tr=%v err=%v", tr, err)
	}
}
