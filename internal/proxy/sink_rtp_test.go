package proxy

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// fakeRTPOutput 是支持直通的输出，记录收到的调用。
type fakeRTPOutput struct {
	Output
	want bool
	sdp  string
	got  []bool
}

// WantRTP 返回设定的开关。
func (f *fakeRTPOutput) WantRTP() bool { return f.want }

// SetSDP 记录收到的 SDP。
func (f *fakeRTPOutput) SetSDP(s string) error { f.sdp = s; return nil }

// WriteRTP 记录每个包的关键帧标记。
func (f *fakeRTPOutput) WriteRTP(_ *rtp.Packet, k bool) { f.got = append(f.got, k) }

// TestProxySinkRTP 支持直通的输出要收到转交的调用；不支持的输出按不需要直通处理，转交不报错。
func TestProxySinkRTP(t *testing.T) {
	plain := &proxySink{Output: struct{ Output }{}}
	if plain.WantRTP() || plain.SetSDP("x") != nil {
		t.Fatal("不支持直通的输出不应要求直通")
	}
	plain.WriteRTP(nil, true)

	f := &fakeRTPOutput{want: true}
	s := &proxySink{Output: f}
	if !s.WantRTP() {
		t.Fatal("应当要求直通")
	}
	if err := s.SetSDP("sdp"); err != nil || f.sdp != "sdp" {
		t.Fatalf("SDP 未转交 %q %v", f.sdp, err)
	}
	s.WriteRTP(nil, true)
	s.WriteRTP(nil, false)
	if len(f.got) != 2 || !f.got[0] || f.got[1] {
		t.Fatalf("包未按序转交 %v", f.got)
	}
	f.want = false
	if s.WantRTP() {
		t.Fatal("输出不需要时不应直通")
	}
}
