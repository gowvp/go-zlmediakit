package rtspserver

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
)

// TestOwnedInterleavedRead 验证各长度交织帧的直接读取，以及相邻控制报文与截断EOF。
func TestOwnedInterleavedRead(t *testing.T) {
	for _, size := range []int{0, 100, 1400, 65535} {
		wire := make([]byte, 4+size)
		wire[0], wire[1] = '$', 6
		binary.BigEndian.PutUint16(wire[2:], uint16(size))
		for i := 4; i < len(wire); i++ {
			wire[i] = byte(i % 251)
		}
		br := bufio.NewReaderSize(bytes.NewReader(append(bytes.Clone(wire), []byte("OPTIONS ")...)), 4096)
		got, err := readOwnedInterleaved(br)
		if err != nil || !bytes.Equal(got, wire) {
			t.Fatalf("size %d frame mismatch: %v", size, err)
		}
		tail, err := br.Peek(8)
		if err != nil || string(tail) != "OPTIONS " {
			t.Fatalf("adjacent RTSP control overwritten: %v", err)
		}
		truncated := wire[:len(wire)-1]
		if _, err := readOwnedInterleaved(bytes.NewReader(truncated)); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("truncated size %d: %v", size, err)
		}
	}
}
