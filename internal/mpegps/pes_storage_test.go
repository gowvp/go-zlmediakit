package mpegps

import (
	"bytes"
	"errors"
	"testing"
)

// TestPacketJumboStorage 验证大型AU晋升不改变内容，消费后小尾帧迁移回原常态背板。
func TestPacketJumboStorage(t *testing.T) {
	var pkt packet
	head := bytes.Repeat([]byte{0x31}, 4096)
	jumbo := bytes.Repeat([]byte{0x42}, 40<<10)
	tail := bytes.Repeat([]byte{0x53}, 1024)
	for _, data := range [][]byte{head, jumbo, tail} {
		if err := appendPacket(&pkt, data); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(pkt.data, bytes.Join([][]byte{head, jumbo, tail}, nil)) {
		t.Fatal("晋升背板改变数据")
	}
	pkt.consumePrefix(len(head) + len(jumbo))
	if got := len(pkt.data); got != len(tail) || !bytes.Equal(pkt.data, tail) {
		t.Fatalf("尾帧迁移错误 len=%d", got)
	}
	if cap(pkt.data) > packetSteadyCap || pkt.small != nil {
		t.Fatalf("消费后仍持有大背板 cap=%d", cap(pkt.data))
	}
}

// TestPacketJumboRetention 未完成超大帧不得提前释放；10MB原始上限保持。
func TestPacketJumboRetention(t *testing.T) {
	var pkt packet
	data := bytes.Repeat([]byte{0x61}, 60<<10)
	if err := appendPacket(&pkt, data); err != nil {
		t.Fatal(err)
	}
	pkt.consumePrefix(512)
	if len(pkt.data) != len(data)-512 || !bytes.Equal(pkt.data, data[512:]) {
		t.Fatal("超大残留被截断")
	}
	if err := appendPacket(&pkt, make([]byte, packetMax)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("超限语义改变：%v", err)
	}
	pkt.consumePrefix(len(pkt.data))
	if cap(pkt.data) > packetSteadyCap || len(pkt.data) != 0 || pkt.small != nil {
		t.Fatalf("已消费大型包未退出晋升状态 cap=%d", cap(pkt.data))
	}
}
