package rtmp

import "sync"

// segmentedBody 持有不可变原码引用。确实需要连续载荷的消费者首次物化后释放分片列表，
// 已经借出的切片仍持有底层数据；所有消费者只读载荷字节。
type segmentedBody struct {
	mu    sync.Mutex
	spans [][]byte
	flat  []byte
	size  int
	head  [2]byte
}

// NewSegmentedVideoPacket 将已经完成的派生视频AU按只读分段表示保存；接管spans列表。
func NewSegmentedVideoPacket(spans [][]byte, ts uint32) *Packet {
	b := &segmentedBody{spans: spans}
	pos := 0
	for _, span := range spans {
		b.size += len(span)
		if pos < len(b.head) {
			pos += copy(b.head[pos:], span)
		}
	}
	p := NewForwardedPacket(TypeVideo, nil, ts)
	p.segmented = b
	return p
}

// usesBorrowedVideo 仅派生分段视频和已由原生RTMP解析器独立持有的完整视频包使用聚集写。
func (p *Packet) usesBorrowedVideo() bool {
	return p.segmented != nil || p.rawVideo && p.Type == TypeVideo
}

// PayloadLen 返回消息体长度，不触发物化。
func (p *Packet) PayloadLen() int {
	if p.segmented != nil {
		return p.segmented.size
	}
	return len(p.Payload)
}

// payloadFirst 是关键帧及配置识别所需的头字节，不因读取类型而物化。
func (p *Packet) payloadFirst(i int) byte {
	if p.segmented != nil {
		return p.segmented.head[i]
	}
	return p.Payload[i]
}

// PayloadBytes 返回连续只读消息体。普通包沿用原始切片；分段包仅在实际需要连续数据时生成。
func (p *Packet) PayloadBytes() []byte {
	b := p.segmented
	if b == nil {
		return p.Payload
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.flat == nil {
		b.flat = make([]byte, 0, b.size)
		for _, span := range b.spans {
			b.flat = append(b.flat, span...)
		}
		b.spans = nil
	}
	return b.flat
}

// appendSpans 追加独立的切片头列表，底层数据在网络发送完成前仍被调用方引用。
func (p *Packet) appendSpans(dst [][]byte) [][]byte {
	b := p.segmented
	if b == nil {
		return append(dst, p.Payload)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.flat != nil {
		return append(dst, b.flat)
	}
	return append(dst, b.spans...)
}
