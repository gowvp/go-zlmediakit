package rtmp

import (
	"bytes"
	"testing"
)

// TestNativeRawVideoBorrowedSpans 原生已完成的连续视频包必须仅借用一个payload span，
// 音频和非原生生成的常规包继续沿用原发送模式。
func TestNativeRawVideoBorrowedSpans(t *testing.T) {
	body := bytes.Repeat([]byte{0x27, 1, 0x80, 0x33}, 20000)
	raw := &Packet{Type: TypeVideo, Timestamp: 0x12345678, Payload: body, rawVideo: true}
	if !raw.usesBorrowedVideo() || (&Packet{Type: TypeAudio, Payload: body}).usesBorrowedVideo() ||
		NewForwardedPacket(TypeVideo, body, 0).usesBorrowedVideo() {
		t.Fatal("未按原生视频范围选择借用路径")
	}
	spans := raw.appendSpans(nil)
	if len(spans) != 1 || len(spans[0]) != len(body) || &spans[0][0] != &body[0] {
		t.Fatal("原始payload被复制")
	}
	for _, chunk := range []int{128, 60000} {
		var h [16]byte
		var c [5]byte
		out, n := appendChunkSpans(nil, spans, raw.PayloadLen(), raw.Timestamp, chunk, &h, &c)
		want, wn, err := appendMessage(nil, TypeVideo, streamMedia, body, raw.Timestamp, chunkVideo, chunk)
		if err != nil || wn != n || !bytes.Equal(bytes.Join(out, nil), want) {
			t.Fatalf("原生视频发送字节错误 chunk=%d err=%v", chunk, err)
		}
	}
}
