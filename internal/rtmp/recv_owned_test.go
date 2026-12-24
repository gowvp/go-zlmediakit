package rtmp

import (
	"bytes"
	"testing"
)

// TestRecvTakesOwnedInput verifies that a partial header keeps the transferred read
// bytes without a full copy; completed message bodies remain separately owned.
// TestRecvTakesOwnedInput 验证独占读取块不重复复制而半包、消息体仍正确。
func TestRecvTakesOwnedInput(t *testing.T) {
	s := &session{stage: stageChunks, parser: newChunkParser()}
	body := []byte{0, 0, 0, 7}
	wire, _, err := appendMessage(nil, msgAck, 0, body, 0, chunkNetwork, 128)
	if err != nil {
		t.Fatal(err)
	}
	first := bytes.Clone(wire[:7])
	if err := s.onRecv(first); err != nil {
		t.Fatal(err)
	}
	if len(s.in) != len(first) || &s.in[0] != &first[0] {
		t.Fatal("partial input was copied instead of accepting unique read ownership")
	}
	second := bytes.Clone(wire[7:])
	if err := s.onRecv(second); err != nil {
		t.Fatal(err)
	}
	if s.in != nil || s.totalBytes != uint64(len(wire)) || s.parser.streams[chunkNetwork].last == nil {
		t.Fatal("fragmented message was not completely parsed")
	}
	clear(first)
	clear(second)
	if got := s.parser.streams[chunkNetwork].last.body; !bytes.Equal(got, body) {
		t.Fatal("completed payload is not independently owned")
	}
}
