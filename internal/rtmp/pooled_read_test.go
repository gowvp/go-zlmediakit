package rtmp

import (
	"bytes"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/netx"
)

func TestPooledReadCopiesOnlyResidual(t *testing.T) {
	s := &session{stage: stageChunks, parser: newChunkParser()}
	body := []byte{0, 0, 0, 7}
	wire, _, err := appendMessage(nil, msgAck, 0, body, 0, chunkNetwork, 128)
	if err != nil {
		t.Fatal(err)
	}
	pool := netx.NewTCPReadBlocks(4096)
	block := make([]byte, 4096)
	copy(block, wire[:7])
	s.onRead(readResult{data: block[:7], pool: pool})
	clear(block)
	if !bytes.Equal(s.in, wire[:7]) {
		t.Fatal("remaining fragment is still shared with reusable buffer")
	}
	copy(block, wire[7:])
	s.onRead(readResult{data: block[:len(wire)-7]})
	clear(block)
	if s.in != nil || !bytes.Equal(s.parser.streams[chunkNetwork].last.body, body) {
		t.Fatal("complete message does not own its bytes")
	}
}
