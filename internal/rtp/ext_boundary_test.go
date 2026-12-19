package rtp

import (
	"bytes"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestAV1TemporalUnit 允许缺失 marker，由下一时间戳结束完整单元。W=0 时每个 OBU 都必须带长度。
func TestAV1TemporalUnit(t *testing.T) {
	m := testMaker(t, 200, 90000)
	d := NewAV1Decoder()
	first := m.Make(media.TrackVideo, []byte{8, 2, 8, 1, 2, 0x30, 2}, false, 40)
	next := m.Make(media.TrackVideo, []byte{0x10, 0x30, 3}, true, 80)
	if len(d.Input(first)) != 0 {
		t.Fatal("不应提前输出")
	}
	got := d.Input(next)
	if len(got) != 2 || got[0].DTS != 40 || got[1].DTS != 80 || !bytes.Equal(got[0].Data, []byte{10, 1, 1, 0x32, 1, 2}) {
		t.Fatalf("跨时间戳解析结果 %+v", got)
	}
}

// TestAV1InvalidSize 对带 size 的残缺 OBU 整帧丢弃，防止下游读到错误长度。
func TestAV1InvalidSize(t *testing.T) {
	m := testMaker(t, 200, 90000)
	d := NewAV1Decoder()
	if got := d.Input(m.Make(media.TrackVideo, []byte{0x18, 10, 3, 1}, true, 40)); len(got) > 0 {
		t.Fatalf("残缺 OBU 仍输出 %+v", got)
	}
}

// TestJPEGTableCache 检查量化表缓存的编号隔离、保留值、缺表和过长输入。
func TestJPEGTableCache(t *testing.T) {
	d := NewJPEGDecoder()
	m := testMaker(t, 200, 90000)
	packet := func(q byte, n int) *Packet {
		head := []byte{0, 0, 0, 0, 1, q, 12, 8, 0, 0, 0, byte(n)}
		return m.Make(media.TrackVideo, append(head, bytes.Repeat([]byte{5}, n)...), true, 40)
	}
	for _, tc := range []struct {
		q         byte
		n, frames int
	}{
		{0, 0, 0}, {100, 0, 0}, {128, 0, 0}, {128, 63, 0}, {128, 192, 0}, {128, 64, 1}, {128, 0, 1}, {129, 0, 0}, {255, 128, 1}, {255, 0, 0},
	} {
		if got := len(d.Input(packet(tc.q, tc.n))); got != tc.frames {
			t.Fatalf("Q=%d 长度=%d 得到 %d 帧", tc.q, tc.n, got)
		}
	}
}

// TestJPEGSmallMTU 要求连首片头部也放不下时停止，不能用负长度切片。
func TestJPEGSmallMTU(t *testing.T) {
	tables := jpegDefaultQtables(50)
	data := jpegBuildJFIF(1, 16, 16, tables[:64], tables[64:], 23)
	data = append(data, 0x01, 0xff, jpegMarkerEOI)
	if len(NewJPEGEncoder(testMaker(t, 64, 90000)).Input(media.Frame{Codec: media.CodecJPEG, Data: data})) != 0 {
		t.Fatal("过小 MTU 仍然出包")
	}
}
