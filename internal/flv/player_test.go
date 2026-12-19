package flv

import (
	"bytes"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// TestParseStream_scriptAndAV 能顺序解析脚本、视频与音频标签。
func TestParseStream_scriptAndAV(t *testing.T) {
	var body bytes.Buffer
	if err := WriteFileHeader(&body, true, true); err != nil {
		t.Fatal(err)
	}
	if err := WriteTag(&body, rtmp.NewDataPacket(rtmp.EncodeAMF0("onMetaData", rtmp.Object{"x": float64(1)}))); err != nil {
		t.Fatal(err)
	}
	if err := WriteTag(&body, &rtmp.Packet{Type: rtmp.TypeVideo, Timestamp: 1, Payload: []byte{1}}); err != nil {
		t.Fatal(err)
	}
	if err := WriteTag(&body, &rtmp.Packet{Type: rtmp.TypeAudio, Timestamp: 2, Payload: []byte{2}}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := ParseStream(bytes.NewReader(body.Bytes()), func(pkt *rtmp.Packet) error {
		n++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("标签数 %d", n)
	}
}

// TestParseStarPts 非法值当 0，合法值原样返回。
func TestParseStarPts(t *testing.T) {
	if ParseStarPts("bad") != 0 || ParseStarPts("") != 0 || ParseStarPts("42") != 42 {
		t.Fatal("ParseStarPts")
	}
}
