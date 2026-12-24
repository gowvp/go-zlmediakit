package rtmp

import (
	"bytes"
	"sync"
	"testing"
)

// TestSegmentedPacketPayload 并发真实连续消费者和原始分段消费者必须共享不可变字节。
func TestSegmentedPacketPayload(t *testing.T) {
	first := []byte{0x17, 1, 0, 0, 0}
	second := bytes.Repeat([]byte{0x31}, 8000)
	want := append(bytes.Clone(first), second...)
	p := NewSegmentedVideoPacket([][]byte{first, second}, 0xabcdef)
	if !p.IsVideoKeyFrame() || p.IsConfigFrame() || p.PayloadLen() != len(want) || p.segmented.flat != nil {
		t.Fatal("类型判断提前物化或错误")
	}
	borrowed := p.appendSpans(nil)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			for range 30 {
				if i%2 == 0 {
					if !bytes.Equal(bytes.Join(p.appendSpans(nil), nil), want) {
						t.Error("分段读取错误")
					}
				} else if !bytes.Equal(p.PayloadBytes(), want) {
					t.Error("连续物化错误")
				}
			}
		})
	}
	wg.Wait()
	if !bytes.Equal(bytes.Join(borrowed, nil), want) || p.segmented.spans != nil || !bytes.Equal(p.segmented.flat, want) {
		t.Fatal("物化后原引用失效或仍保留两份历史")
	}
}

// TestSegmentedWireExact 对真实发送构造与既有appendMessage逐字节差分，跨chunk及扩展戳。
func TestSegmentedWireExact(t *testing.T) {
	body := bytes.Repeat([]byte{0x17, 1, 0x80, 0x33, 0xff}, 30001)
	spans := [][]byte{body[:1], body[1:13], body[13:1000], body[1000:]}
	for _, chunk := range []int{128, 4096, 60000} {
		for _, stamp := range []uint32{0, 0xfffffe, 0xffffff, 0x12345678} {
			var h [16]byte
			var c [5]byte
			actual, n := appendChunkSpans(nil, spans, len(body), stamp, chunk, &h, &c)
			want, wn, err := appendMessage(nil, TypeVideo, streamMedia, body, stamp, chunkVideo, chunk)
			if err != nil || n != wn || !bytes.Equal(bytes.Join(actual, nil), want) {
				t.Fatalf("chunk=%d stamp=%x n=%d want=%d err=%v", chunk, stamp, n, wn, err)
			}
		}
	}
}
