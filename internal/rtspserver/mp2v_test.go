package rtspserver

import (
	"bytes"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// TestMP2VPublisher 验证接收器能剥离 RFC 2250 扩展头，丢片后只能在完整关键帧恢复。
func TestMP2VPublisher(t *testing.T) {
	decode := extraDecoder(media.CodecMP2V)
	if decode == nil {
		t.Fatal("MP2V 没有注册接收解包器")
	}
	m, err := rtp.NewMaker(rtp.MakerConfig{PayloadType: 32, MTU: 1400, SampleRate: 90000, Seq: 65534})
	if err != nil {
		t.Fatal(err)
	}
	key := []byte{0, 0, 1, 0, 0, 8, 1}
	// 分别构造截断扩展头、坏分片和完整帧，所有包共用同一个序号发生器。
	packet := func(stamp uint64, mark bool, b []byte) *rtp.Packet {
		return m.Make(media.TrackVideo, b, mark, stamp)
	}
	head := []byte{4, 0, 1, 0, 1, 2, 3, 4}
	if len(decode(packet(1, true, head))) != 0 {
		t.Fatal("截断包产出了帧")
	}
	if len(decode(packet(2, false, append(head, key[:3]...)))) != 0 {
		t.Fatal("首片提前出帧")
	}
	packet(2, false, head)
	if len(decode(packet(2, true, append(head, key[3:]...)))) != 0 {
		t.Fatal("丢片后仍然出帧")
	}
	if len(decode(packet(3, true, []byte{0, 0, 2, 0, 0, 0, 1, 0, 0, 16}))) != 0 {
		t.Fatal("丢片后提前恢复")
	}
	if len(decode(packet(4, false, append(head, key[:3]...)))) != 0 {
		t.Fatal("分片提前出帧")
	}
	got := decode(packet(4, true, append(head, key[3:]...)))
	if len(got) != 1 || !got[0].IsKey() || got[0].DTS != 4 || !bytes.Equal(got[0].Data, key) {
		t.Fatalf("恢复的关键帧异常 %+v", got)
	}
}
