package media

import (
	"bytes"
	"sync"
	"testing"
)

// payloadAppender 让测试能在新接口未实现的旧基线上编译并明确失败。
type payloadAppender interface {
	AppendPayload([]byte) []byte
	PayloadLen() int
}

// expectPayloadAppender 取得不要求连续物化的媒体载荷写入能力。
func expectPayloadAppender(t *testing.T, f Frame) payloadAppender {
	t.Helper()
	a, ok := any(f).(payloadAppender)
	if !ok {
		t.Fatal("缺少不物化的载荷追加方法")
	}
	return a
}

// TestAppendPayloadPreservesFragments 直接拷入目标不能缓存完整AnnexB、改变原RTP分片或不一致的声明长度行为。
func TestAppendPayloadPreservesFragments(t *testing.T) {
	a := bytes.Repeat([]byte{0x80}, 1400)
	b := bytes.Repeat([]byte{0x32}, 1100)
	want := append(append([]byte{0x65}, a...), b...)
	// declared size 不符时旧物化依旧按真实分片写入。
	f := NewFragmentedNAL(CodecH264, 42, [2]byte{0x65}, 1, [][]byte{a, b}, len(want)+1)
	appendTo := expectPayloadAppender(t, f)
	dst := make([]byte, 1, 1+len(want))
	dst[0] = 7
	got := appendTo.AppendPayload(dst)
	if appendTo.PayloadLen() != len(want) || !bytes.Equal(got, append([]byte{7}, want...)) || f.fragmented.data != nil || len(f.fragmented.parts) != 2 {
		t.Fatal("直接载荷写入改变字节、声明长度处理或提前物化")
	}
	got[2] ^= 1
	if !bytes.Equal(appendTo.AppendPayload(nil), want) {
		t.Fatal("目标写入改变不可变分片")
	}
	if !bytes.Equal(f.Payload(), want) || f.fragmented.parts != nil {
		t.Fatal("后续连续消费者不能正常物化")
	}
	if !bytes.Equal(appendTo.AppendPayload(nil), want) {
		t.Fatal("物化后直接写入不一致")
	}
}

// TestAppendPayloadFillerAndConcurrent 与其它真实连续消费者并发，标准填充及分片必须逐字节一致。
func TestAppendPayloadFillerAndConcurrent(t *testing.T) {
	filler := append([]byte{12}, bytes.Repeat([]byte{0xff}, 2047)...)
	filler = append(filler, 0x80)
	f, ok := CompactH264Filler(0, filler)
	if !ok {
		t.Fatal("填充未紧凑化")
	}
	a := expectPayloadAppender(t, f)
	if !bytes.Equal(a.AppendPayload(nil), filler) || f.fragmented.data != nil {
		t.Fatal("填充直接恢复错误或提前物化")
	}
	nal := append([]byte{0x26, 1}, bytes.Repeat([]byte{0x80}, 2400)...)
	normal := NewFragmentedNAL(CodecH265, 10, [2]byte{0x26, 1}, 2, [][]byte{nal[2:1200], nal[1200:]}, len(nal))
	b := expectPayloadAppender(t, normal)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			for range 10 {
				if i%2 == 0 {
					if !bytes.Equal(a.AppendPayload(nil), filler) || !bytes.Equal(b.AppendPayload(nil), nal) {
						t.Error("直接写入字节不一致")
					}
				} else if !bytes.Equal(f.Payload(), filler) || !bytes.Equal(normal.Payload(), nal) {
					t.Error("连续物化字节不一致")
				}
			}
		})
	}
	wg.Wait()
}
