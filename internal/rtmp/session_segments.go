package rtmp

import (
	"encoding/binary"
	"io"
	"net"
)

// canWriteSegmented 仅裸TCP使用聚集写；TLS及其他连接沿用连续写入。
func (s *session) canWriteSegmented() bool {
	if s.conn == nil {
		return false
	}
	_, ok := s.conn.Conn.(*net.TCPConn)
	return ok
}

// appendChunkSpans 生成RTMP fmt0/fmt3的头和只读载荷切片，不生成整份wire消息。
// header和continuation由调用方提供私有缓冲，不能被其他并发发送者使用。
func appendChunkSpans(dst net.Buffers, body [][]byte, size int, stamp uint32, chunk int, header *[16]byte, continuation *[5]byte) (net.Buffers, int) {
	ext := stamp >= extendedStamp
	field := min(stamp, uint32(extendedStamp))
	*header = [16]byte{chunkVideo, byte(field >> 16), byte(field >> 8), byte(field), byte(size >> 16), byte(size >> 8), byte(size), TypeVideo, 1, 0, 0, 0}
	*continuation = [5]byte{0xc0 | chunkVideo}
	hlen, clen := 12, 1
	if ext {
		binary.BigEndian.PutUint32(header[12:], stamp)
		binary.BigEndian.PutUint32(continuation[1:], stamp)
		hlen, clen = 16, 5
	}
	dst = append(dst, header[:hlen])
	written, remain := hlen, chunk
	for _, span := range body {
		for len(span) > 0 {
			if remain == 0 {
				dst = append(dst, continuation[:clen])
				written += clen
				remain = chunk
			}
			n := min(remain, len(span))
			dst = append(dst, span[:n])
			written += n
			span = span[n:]
			remain -= n
		}
	}
	return dst, written
}

// sendSegmentedMedia 保证已排队的控制消息先发送，媒体发送和确认沿用同一会话排序。
// 仅此同步调用持有借用的原码片段；发送完成或失败都释放会话中对片段的引用。
// 允许超长：同一批发送、计数和片段引用必须按会话时序处理。
func (s *session) sendSegmentedMedia(p *Packet) error {
	if len(s.out) > 0 {
		s.flush()
		if s.closing {
			return s.endErr
		}
	}
	s.mediaSpans = p.appendSpans(s.mediaSpans[:0])
	wire, n := appendChunkSpans(s.wireSpans[:0], s.mediaSpans, p.PayloadLen(), p.Timestamp, s.chunkSizeOut, &s.mediaHeader, &s.mediaContinuation)
	// WriteBuffers 会移动切片头；独占wire数组保留原始范围以便清理全部引用。
	view := wire
	s.totalBytes += uint64(n)
	s.bytesSent += uint64(n)
	written, err := s.conn.WriteBuffers(&view)
	if s.trafficCounter != nil && s.trafficPlayer {
		s.trafficCounter.Out(int(written))
	}
	clear(wire)
	clear(s.mediaSpans)
	// 每会话只缓存常见尺寸的描述符，异常大AU不能使其永久扩张。
	if cap(wire) <= 256 {
		s.wireSpans = wire[:0]
	} else {
		s.wireSpans = nil
	}
	if cap(s.mediaSpans) <= 256 {
		s.mediaSpans = s.mediaSpans[:0]
	} else {
		s.mediaSpans = nil
	}
	if err == nil && written != int64(n) {
		err = io.ErrShortWrite
	}
	if err != nil {
		s.shutdown(endPeer, err)
		return err
	}
	if s.windowSize > 0 && s.bytesSent-s.bytesSentLast >= uint64(s.windowSize) {
		s.bytesSentLast = s.bytesSent
		return s.sendAck(uint32(s.bytesSent))
	}
	return nil
}
