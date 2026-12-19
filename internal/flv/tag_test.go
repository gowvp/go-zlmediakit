package flv

import (
	"bytes"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// TestWriteFileHeader 文件头 9 字节与紧随其后的 PreviousTagSize0 须与规范一致。
func TestWriteFileHeader(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteFileHeader(&buf, true, true); err != nil {
		t.Fatal(err)
	}
	want := append([]byte("FLV\x01\x05\x00\x00\x00\x09"), 0, 0, 0, 0)
	if !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("头 %x 想要 %x", buf.Bytes(), want)
	}
}

// TestWriteTag_roundTrip 标签长度与时间戳字段按大端写入，PreviousTagSize 等于头加长加体。
func TestWriteTag_roundTrip(t *testing.T) {
	pkt := &rtmp.Packet{Type: rtmp.TypeVideo, Timestamp: 0x12345678, Payload: []byte{0x17, 0x01, 0x02}}
	var buf bytes.Buffer
	if err := WriteTag(&buf, pkt); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := ParseStream(bytes.NewReader(append([]byte("FLV\x01\x05\x00\x00\x00\x09\x00\x00\x00\x00"), buf.Bytes()...)), func(got *rtmp.Packet) error {
		n++
		if got.Type != rtmp.TypeVideo || got.Timestamp != pkt.Timestamp || !bytes.Equal(got.Payload, pkt.Payload) {
			t.Fatalf("解析 %+v 想要 %+v", got, pkt)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("标签数 %d", n)
	}
}
