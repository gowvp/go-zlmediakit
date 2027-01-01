package rtspserver

import (
	"bufio"
	"encoding/binary"
	"io"
)

// recordingTCPReader 保持原每次底层Read更新空闲期限、统计真实网络读量的行为。
type recordingTCPReader struct{ s *session }

// Read 沿用连接的正常读取语义并记录或借用本次缓冲，保持截止时间与字节统计。
func (r recordingTCPReader) Read(p []byte) (int, error) {
	n, err := r.s.read(p)
	r.s.total.Add(uint64(n))
	r.s.trafficIn(n)
	return n, err
}

// readOwnedInterleaved 在确认交织帧起点后按16位声明长度读取独占完整帧。
// bufio可以将大于其缓冲的读直接交给目标字节，避免再次拷贝RTP。
func readOwnedInterleaved(r io.Reader) ([]byte, error) {
	var head [4]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return nil, err
	}
	data := make([]byte, 4+int(binary.BigEndian.Uint16(head[2:])))
	copy(data, head[:])
	if _, err := io.ReadFull(r, data[4:]); err != nil {
		return nil, err
	}
	return data, nil
}

// readRecordingTCP 在已RECORD的原生TCP连接使用4KiB预读和精确包读取。
// 非交织帧及跨边界正文仍进入原分帧器，不更改控制/异常恢复和合法报文大小。
func (s *session) readRecordingTCP() {
	r := bufio.NewReaderSize(recordingTCPReader{s}, viewerReadSize)
	var control [viewerReadSize]byte
	for {
		if s.splitter.CanReadInterleaved() {
			first, err := r.Peek(1)
			if err != nil {
				s.disconnected = true
				return
			}
			if first[0] == '$' {
				frame, err := readOwnedInterleaved(r)
				if err != nil {
					s.disconnected = true
					return
				}
				if err := s.handleInterleaved(frame, true); err != nil {
					return
				}
				continue
			}
		}
		n, err := r.Read(control[:])
		pkts, splitErr := s.splitter.FeedBorrowed(control[:n])
		if handleErr := s.handlePackets(pkts); handleErr != nil {
			return
		}
		if err != nil || splitErr != nil {
			s.disconnected = err != nil && splitErr == nil
			return
		}
	}
}
