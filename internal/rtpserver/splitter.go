package rtpserver

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// TCP 收流的分帧规则：每个 RTP 包前面有 2 字节的大端长度（GB28181 的 RTP over TCP）。
// 另外兼容两种变体：RTSP 交织格式（先有 '$' 和通道号，再有 2 字节长度）和海康 ehome（头部带 256 字节的私有头）。
const (
	// ehomeOffset 是 ehome 私有头的长度，加上 4 字节的前导才是 RTP 包的位置。
	ehomeOffset = 256

	// ehomeCheckCount 是连接刚建立时最多检查几次「是不是 ehome」，超过就认为不是。
	ehomeCheckCount = 3

	// maxCacheSize 是分帧缓存的上限：残留数据超过它就清空并报错，防止对端发畸形数据撑爆内存。
	maxCacheSize = 4 * 1024 * 1024

	// ssrcOffset 是 SSRC 在「2 字节长度加 RTP 头」里的位置（2 + 4 + 4）。
	ssrcOffset = 2 + 4 + 4

	// psHeaderOffset 是 PS 系统头标志（00 00 01 BB）相对「2 字节长度」起点的位置：
	// 2 字节长度、12 字节 RTP 头、20 字节 PS pack 头与 4 字节前缀之后。
	psHeaderOffset = 2 + 4 + 4 + 4 + 20

	// rtpHeaderMin 是读出 SSRC 所需的最短 RTP 报文长度。
	rtpHeaderMin = 12
)

// errSplitLogic 表示上层给出的包尾位置不在缓存范围内，对应官方抛出的「上层分包逻辑异常」，连接应当断开。
var errSplitLogic = errors.New("rtpserver: 上层分包逻辑异常")

// errCacheTooBig 表示分帧缓存里残留的数据超过上限。
var errCacheTooBig = errors.New("rtpserver: 分帧缓存过大")

// splitter 把 TCP 字节流切成一个个 RTP 包。切包规则（含上下文恢复）由 searchTail 决定，
// 一次输入里切出几个包就回调几次 onPacket。它不是并发安全的，一个连接对应一个。
type splitter struct {
	buf []byte

	// 以下三项是 ehome、RTSP 交织格式的自动识别状态，初值和官方一致。
	isEhome       bool
	checkEhome    int
	isInterleaved bool
	offset        int

	// searchTail 默认是 defaultTail；会话进入「搜索恢复」状态后换成按 SSRC 或 PS 头搜索的实现。
	searchTail func(data []byte) (int, bool)

	// onPacket 收到一个完整的包；data 只在回调期间有效。
	onPacket func(data []byte)
}

// newSplitter 创建分帧器，onPacket 在每个 RTP 包切出来时调用。
func newSplitter(onPacket func(data []byte)) *splitter {
	s := &splitter{checkEhome: ehomeCheckCount, isInterleaved: true, onPacket: onPacket}
	s.searchTail = s.defaultTail
	return s
}

// input 喂入新到的字节，切出尽可能多的包；多出来的半个包留着等下次。
// 返回错误表示连接必须断开：缓存超限，或包尾位置非法。
func (s *splitter) input(data []byte) error {
	if len(s.buf) > maxCacheSize {
		size := len(s.buf)
		s.buf = nil
		return fmt.Errorf("%w: 已清空 %d 字节", errCacheTooBig, size)
	}
	work := data
	if len(s.buf) > 0 {
		work = append(s.buf, data...)
	}
	ptr := 0
	for ptr < len(work) {
		idx, ok := s.searchTail(work[ptr:])
		if !ok || idx == 0 {
			break
		}
		if idx < 0 || idx > len(work)-ptr {
			s.buf = nil
			return errSplitLogic
		}
		header := work[ptr : ptr+idx]
		start := ptr
		ptr += idx
		s.onHeader(work, start, header)
	}
	if ptr >= len(work) {
		s.buf = nil
		return nil
	}
	s.buf = append(s.buf[:0], work[ptr:]...)
	return nil
}

// onHeader 处理切出来的一段（官方的 onRecvHeader）：去掉长度前缀；ehome 的包头第 13 个字节是 '\r' 时，
// 把前 12 个字节整体后移一位，吃掉多出来的那个字节；然后交给上层。
// 搜索恢复时切出的是丢弃用的残片，长度可能比前缀还短，这时只把前缀之后的内存当作数据交上去，
// 让上层按「正在搜索」的状态丢掉它。
func (s *splitter) onHeader(work []byte, start int, header []byte) {
	from := start + s.offset
	to := start + len(header)
	if from > len(work) {
		from = len(work)
	}
	if to < from {
		to = from
	}
	pkt := work[from:to]
	if s.isEhome && len(pkt) > rtpHeaderMin && pkt[12] == '\r' {
		copy(pkt[1:13], pkt[:12])
		pkt = pkt[1:]
	}
	s.onPacket(pkt)
}

// isEhomeHeader 判断数据开头是不是海康 ehome 的私有头（01 00 xx，xx 不为 0）。
func isEhomeHeader(data []byte) bool {
	return len(data) >= 4 && data[0] == 0x01 && data[1] == 0x00 && data[2] >= 0x01
}

// defaultTail 是正常状态下找包尾的规则：数据不足 4 字节先等；
// 开头几次先看是不是 ehome；再看是不是 RTSP 交织（'$' 开头）；否则按「2 字节长度加包」处理。
func (s *splitter) defaultTail(data []byte) (int, bool) {
	if len(data) < 4 {
		return 0, false
	}
	if s.checkEhome > 0 {
		if isEhomeHeader(data) {
			if len(data) < ehomeOffset+4 {
				return 0, false
			}
			s.offset = ehomeOffset + 4
			s.isEhome = true
			idx, ok := lengthTail(data[ehomeOffset+2:])
			return ehomeOffset + 2 + idx, ok
		}
		s.checkEhome--
	}
	if s.isInterleaved {
		if data[0] == '$' {
			s.offset = 4
			idx, ok := lengthTail(data[2:])
			return 2 + idx, ok
		}
		s.isInterleaved = false
	}
	s.offset = 2
	return lengthTail(data)
}

// lengthTail 按开头 2 字节的大端长度算出包尾位置（含这 2 字节）；数据不够返回 false。
func lengthTail(data []byte) (int, bool) {
	if len(data) < 2 {
		return 0, false
	}
	n := int(binary.BigEndian.Uint16(data))
	if len(data) < n+2 {
		return 0, false
	}
	return 2 + n, true
}

// findSSRC 在 data 里从 minOffset 开始找 4 字节的 SSRC，返回位置；找不到返回 -1。
// minOffset 保证命中点前面有足够的字节可以回退到包的起点。
func findSSRC(data []byte, ssrc uint32, minOffset int) int {
	var want [4]byte
	binary.BigEndian.PutUint32(want[:], ssrc)
	for i := max(minOffset, 0); i+4 <= len(data); i++ {
		if data[i] == want[0] && data[i+1] == want[1] && data[i+2] == want[2] && data[i+3] == want[3] {
			return i
		}
	}
	return -1
}

// findPSHeaderFlag 在 data 里从 minOffset 开始找 PS 系统头标志 00 00 01 BB，返回位置；找不到返回 -1。
func findPSHeaderFlag(data []byte, minOffset int) int {
	for i := max(minOffset, 0); i+4 <= len(data); i++ {
		if data[i] == 0 && data[i+1] == 0 && data[i+2] == 1 && data[i+3] == 0xbb {
			return i
		}
	}
	return -1
}

// searchState 是 TCP 搜索恢复的两个标志：searching 表示正在搜索，finished 表示已经定位到包头、
// 下一个被丢弃的残片收完后就结束搜索。
type searchState struct {
	searching, finished bool
}

// searchBySSRC 在 data 里按 SSRC 找下一个 RTP 包的起点（含 2 字节长度），用来在丢包或错位后恢复。
// 做法：找到第一个 SSRC，按它前面的长度字段跳到下一个包，在那里应当还能找到同一个 SSRC，
// 且两个 SSRC 的间隔恰好等于长度加 2 或加 4（交织格式）才认定恢复成功；否则只返回第二个 SSRC 回退后的位置。
// 命中点前面不够回退 ssrcOffset 个字节的伪匹配一律不认。返回 -1 表示没找到，此时不改动 st。
func searchBySSRC(data []byte, ssrc uint32, st *searchState) int {
	first := findSSRC(data, ssrc, ssrcOffset)
	if first < 0 {
		return -1
	}
	lenPtr := first - ssrcOffset
	rtpLen := int(data[lenPtr])<<8 | int(data[lenPtr+1])
	remaining := len(data) - first
	if rtpLen > remaining {
		return -1
	}
	rest := data[first+rtpLen:]
	second := findSSRC(rest, ssrc, 2)
	if second < 0 {
		return -1
	}
	gap := rtpLen + second
	if gap == rtpLen+2 || gap == rtpLen+4 {
		st.finished = true
		if lenPtr == 0 {
			st.searching = false
		}
		return lenPtr
	}
	return first + rtpLen + second - ssrcOffset
}

// searchByPSHeaderFlag 在 data 里按 PS 系统头标志找下一个 RTP 包的起点，成功时从该包的 RTP 头里取出 SSRC 更新 ssrc。
// 命中点前面不够回退 psHeaderOffset 个字节的伪匹配一律不认。返回 -1 表示没找到，此时 ssrc 和 st 都不改动。
func searchByPSHeaderFlag(data []byte, ssrc *uint32, st *searchState) int {
	flag := findPSHeaderFlag(data, psHeaderOffset)
	if flag < 0 {
		return -1
	}
	start := flag - psHeaderOffset
	st.finished = true
	if start == 0 {
		st.searching = false
	}
	if v, ok := readSSRC(data[start+2:]); ok {
		*ssrc = v
	}
	return start
}

// readSSRC 从 RTP 报文里读出 SSRC；报文短于 12 字节读不出。
func readSSRC(rtp []byte) (uint32, bool) {
	if len(rtp) < rtpHeaderMin {
		return 0, false
	}
	return binary.BigEndian.Uint32(rtp[8:]), true
}
