package rtsp

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

// TestSplitterBorrowedMatchesGolden 对所有已录制的分块输入逐包比较，并模拟覆盖下一次网络读缓冲。
func TestSplitterBorrowedMatchesGolden(t *testing.T) {
	cases, err := rtspwire.LoadFramingCases(framingCaseDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			var owned, borrowed Splitter
			owned.EnableInterleaved(c.Setup)
			borrowed.EnableInterleaved(c.Setup)
			for i := range c.Chunks {
				data := bytes.Clone(c.Bytes(i))
				want, wantErr := owned.Feed(data)
				got, gotErr := borrowed.FeedBorrowed(data)
				if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotErr, wantErr) {
					t.Fatalf("第%d段分帧不同：got=%+v/%v want=%+v/%v", i, got, gotErr, want, wantErr)
				}
				clear(data)
			}
		})
	}
}

// TestSplitterBorrowedTailOwnership 验证半包不依赖已复用的读取缓冲，完整帧明确允许借用。
func TestSplitterBorrowedTailOwnership(t *testing.T) {
	var sp Splitter
	sp.EnableInterleaved(true)
	buf := []byte("$\x01\x00\x02ab$\x01\x00\x03x")
	got, err := sp.FeedBorrowed(buf)
	if err != nil || len(got) != 1 || &got[0].Frame[0] != &buf[0] {
		t.Fatalf("完整帧未借用：%v %v", got, err)
	}
	clear(buf)
	got, err = sp.FeedBorrowed([]byte("yz"))
	if err != nil || len(got) != 1 || string(got[0].Frame) != "$\x01\x00\x03xyz" {
		t.Fatalf("半包在缓冲复用后损坏：%v %v", got, err)
	}
}

// BenchmarkSplitterInterleaved 测量完整的同一批 16 个交织帧，不修改输入大小和分帧结果。
func BenchmarkSplitterInterleaved(b *testing.B) {
	packet := append([]byte{'$', 0, 0x05, 0x00}, make([]byte, 1280)...)
	data := bytes.Repeat(packet, 16)
	for _, tc := range []struct {
		name string
		feed func(*Splitter, []byte) ([]Packet, error)
	}{
		{"owned", (*Splitter).Feed},
		{"borrowed", (*Splitter).FeedBorrowed},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var sp Splitter
			sp.EnableInterleaved(true)
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				packets, err := tc.feed(&sp, data)
				if err != nil || len(packets) != 16 {
					b.Fatal(err, len(packets))
				}
			}
		})
	}
}
