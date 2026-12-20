package hls

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// defaultSegmentMs 是切片时长算出来不大于 0 时的兜底值（毫秒），和官方一致。
	defaultSegmentMs = 100
	// targetDurationRound 是 EXT-X-TARGETDURATION 向上取整到秒用的加数。
	targetDurationRound = 999
	// extinfPrecision 是 EXTINF 时长保留的有效数字位数：官方用 C++ 流输出的 setprecision(3)，
	// 所以 12.345 秒会写成 12.3，1234 毫秒写成 1.23，这是对外可见的行为，必须照旧。
	extinfPrecision = 3
	// programDateTimeLayout 是 EXT-X-PROGRAM-DATE-TIME 的时间格式（UTC，毫秒，带 Z）。
	programDateTimeLayout = "2006-01-02T15:04:05.000Z"
)

// segment 是 m3u8 里一个切片的记录。
type segment struct {
	startMs    int64 // 分片在完整媒体时间轴中的起点，滑窗后仍然有效。
	size       int64 // 实际写出的分片字节数，供 DASH 计算带宽。
	durationMs int
	name       string // 写进 m3u8 的名字：相对目录加文件名，带参数时后面接 ?参数
	dateTime   string // EXT-X-PROGRAM-DATE-TIME 的值，没开启时为空
}

// makerOptions 是切片器的切片参数，来源于 config.ini 的 [hls] 段。
type makerOptions struct {
	segDuration     float32 // hls.segDur，单位秒
	segNumber       uint32  // hls.segNum，0 表示点播
	segDelay        uint32  // hls.segDelay
	segRetain       uint32  // hls.segRetain
	segKeep         bool    // hls.segKeep
	fastRegister    bool    // hls.fastRegister
	programDateTime bool    // hls.programDateTime
	isFMP4          bool    // protocol.enable_hls_fmp4

	writeDASH func(string, bool) // fMP4 共用同一批分片，刷新时只更新内存。
	codecs    string
	haveVideo bool
}

// makerSink 是切片器的输出端：由它真正创建、写入和删除切片文件、写索引文件。
type makerSink interface {
	// openSegment 新开一个切片，返回写进 m3u8 的名字。
	openSegment(index uint64) string
	// delSegment 删除序号为 index 的切片文件。
	delSegment(index uint64)
	// writeSegment 往当前切片追加数据。
	writeSegment(data []byte)
	// writeIndex 写 m3u8 索引；delay 为真是带延迟窗口的那一份。
	writeIndex(text string, delay bool)
	// flushSegment 关闭当前切片，durationMs 是它的时长，dateTime 是它的 EXT-X-PROGRAM-DATE-TIME（没开启为空）。
	flushSegment(durationMs uint64, dateTime string)
}

// maker 是 HLS 切片状态机：按关键帧和时长切片，维护滑动窗口，生成 m3u8 文本。
// 规则对应官方 HlsMaker。它不是并发安全的，由 Recorder 持锁串行调用。
type maker struct {
	opt  makerOptions
	sink makerSink
	now  func() time.Time

	dash             dashClock
	totalMs          int64
	segmentBytes     int64
	fileIndex        uint64
	lastTimestamp    uint64
	lastSegTimestamp uint64
	lastSegWallClock time.Time
	lastSegDateTime  string
	lastFileName     string
	segments         []segment
}

// newMaker 创建切片器，now 是取墙上时间的函数（EXT-X-PROGRAM-DATE-TIME 用）。
func newMaker(opt makerOptions, sink makerSink, now func() time.Time) *maker {
	return &maker{opt: opt, sink: sink, now: now}
}

// isLive 返回是不是直播：切片个数大于 0 是直播，等于 0 是点播（一直累积、不删除）。
func (m *maker) isLive() bool { return m.opt.segNumber != 0 }

// isKeep 返回是否一直保留切片文件。
func (m *maker) isKeep() bool { return m.opt.segKeep }

// inputData 输入一批 TS 数据。timestamp 是它的时间戳（毫秒），idr 表示这里是可以切片的关键位置。
// data 为 nil 表示轨道被重置，当前切片要收尾。
func (m *maker) inputData(data []byte, timestamp uint64, idr bool) {
	if len(data) == 0 {
		m.flushLastSegment(false)
		return
	}
	if timestamp < m.lastTimestamp {
		// 时间戳回退了，切片时长重新计时。
		m.lastSegTimestamp, m.lastTimestamp = timestamp, timestamp
	}
	if idr {
		m.addNewSegment(timestamp)
	}
	if m.lastFileName != "" {
		m.sink.writeSegment(data)
		if m.opt.isFMP4 {
			m.segmentBytes += int64(len(data))
			m.publishDASH(false, true)
		}
		m.lastTimestamp = timestamp
	}
}

// addNewSegment 在遇到关键位置时尝试开新切片：前两个切片（开了 fastRegister 就是前两个，否则只有第一个）
// 一遇到关键位置就切，之后要等当前切片够长。时间差用无符号数相减，和官方一致（时间戳回退时会被当成「够长」）。
func (m *maker) addNewSegment(stamp uint64) {
	fast := uint64(0)
	if m.opt.fastRegister {
		fast = 1
	}
	if m.fileIndex > fast && float32(stamp-m.lastSegTimestamp) < m.opt.segDuration*1000 {
		return
	}
	m.flushLastSegment(false)
	m.lastFileName = m.sink.openSegment(m.fileIndex)
	m.fileIndex++
	m.lastSegTimestamp = m.lastTimestamp
	if m.lastTimestamp == 0 {
		m.lastSegTimestamp = stamp
	}
	m.lastSegWallClock = m.now()
}

// flushLastSegment 收尾当前切片：计算时长，加入列表，删除过期切片，通知输出端关闭文件，再写索引。
// eof 为真时索引末尾带 EXT-X-ENDLIST。
func (m *maker) flushLastSegment(eof bool) {
	if m.lastFileName == "" {
		return
	}
	dur := int(m.lastTimestamp - m.lastSegTimestamp)
	if dur <= 0 {
		dur = defaultSegmentMs
	}
	m.lastSegDateTime = ""
	if m.opt.programDateTime {
		m.lastSegDateTime = m.lastSegWallClock.UTC().Format(programDateTimeLayout)
	}
	m.segments = append(m.segments, segment{startMs: m.totalMs, size: m.segmentBytes, durationMs: dur, name: m.lastFileName, dateTime: m.lastSegDateTime})
	m.totalMs += int64(dur)
	m.segmentBytes = 0
	m.lastFileName = ""
	m.delOldSegment()
	m.sink.flushSegment(uint64(dur), m.lastSegDateTime)
	m.makeIndexFile(false, eof)
	if m.opt.segDelay > 0 {
		m.makeIndexFile(true, eof)
	}
	if m.opt.isFMP4 {
		m.publishDASH(eof, false)
	}
}

// delOldSegment 维护滑动窗口：m3u8 里只留 segNum 个（加 segDelay 个延迟窗口），
// 磁盘上再多留 segRetain 个，防止播放器还没下完就被删。点播和一直保留时什么也不删。
func (m *maker) delOldSegment() {
	if m.opt.segNumber == 0 || m.opt.segKeep {
		return
	}
	window := uint64(m.opt.segNumber) + uint64(m.opt.segDelay)
	if m.fileIndex > window {
		m.segments = m.segments[1:]
	}
	if keep := window + uint64(m.opt.segRetain); m.fileIndex > keep {
		m.sink.delSegment(m.fileIndex - keep - 1)
	}
}

// makeIndexFile 生成并写出 m3u8 索引。includeDelay 为真时窗口里多包含 segDelay 个切片（hls_delay.m3u8 用）。
func (m *maker) makeIndexFile(includeDelay, eof bool) {
	list := slices.Clone(m.segments)
	if !includeDelay && m.opt.segNumber > 0 && len(list) > int(m.opt.segNumber) {
		list = list[len(list)-int(m.opt.segNumber):]
	}
	var sb strings.Builder
	if m.opt.isFMP4 {
		sb.WriteString("#EXTM3U\n#EXT-X-VERSION:7\n")
	} else {
		sb.WriteString("#EXTM3U\n#EXT-X-VERSION:4\n")
	}
	if m.opt.segNumber == 0 {
		sb.WriteString("#EXT-X-PLAYLIST-TYPE:EVENT\n")
	} else {
		sb.WriteString("#EXT-X-ALLOW-CACHE:NO\n")
	}
	fmt.Fprintf(&sb, "#EXT-X-TARGETDURATION:%d\n", targetDuration(list))
	fmt.Fprintf(&sb, "#EXT-X-MEDIA-SEQUENCE:%d\n", m.mediaSequence(includeDelay))
	if m.opt.isFMP4 {
		sb.WriteString("#EXT-X-MAP:URI=\"init.mp4\"\n")
	}
	writeSegments(&sb, list)
	if eof {
		sb.WriteString("#EXT-X-ENDLIST\n")
	}
	m.sink.writeIndex(sb.String(), includeDelay)
}

// mediaSequence 返回窗口里第一个切片的序号：已经切出的切片数超过窗口大小时是差值，否则是 0。
func (m *maker) mediaSequence(includeDelay bool) uint64 {
	if m.opt.segNumber == 0 {
		return 0
	}
	window := uint64(m.opt.segNumber)
	if includeDelay {
		window += uint64(m.opt.segDelay)
	}
	if m.fileIndex > window {
		return m.fileIndex - window
	}
	return 0
}

// targetDuration 返回 EXT-X-TARGETDURATION：窗口里最长切片的时长向上取整到秒。
func targetDuration(list []segment) int {
	longest := 0
	for _, s := range list {
		longest = max(longest, s.durationMs)
	}
	return (longest + targetDurationRound) / 1000
}

// writeSegments 把切片列表写成 m3u8 里的条目：每个切片前可选一行时间，再是 EXTINF 和名字。
func writeSegments(sb *strings.Builder, list []segment) {
	for _, s := range list {
		if s.dateTime != "" {
			fmt.Fprintf(sb, "#EXT-X-PROGRAM-DATE-TIME:%s\n", s.dateTime)
		}
		fmt.Fprintf(sb, "#EXTINF:%s,\n%s\n", formatExtinf(s.durationMs), s.name)
	}
}

// formatExtinf 按 C++ 流输出 setprecision(3) 的规则格式化秒数：最多 3 位有效数字，去掉多余的 0，
// 数值太大时用指数形式（比如 1000 秒写成 1e+03）。
func formatExtinf(ms int) string {
	return strconv.FormatFloat(float64(ms)/1000.0, 'g', extinfPrecision, 64)
}

// reset 清掉切片状态，回到刚创建时的样子（按需转协议清缓存时用）。
func (m *maker) reset() {
	*m = maker{opt: m.opt, sink: m.sink, now: m.now}
}
