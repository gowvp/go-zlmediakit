package mpegps

import "errors"

// ErrTooBig 表示暂存缓冲超过 512KB 上限（对应上游 -E2BIG）。
var ErrTooBig = errors.New("mpegps: 暂存缓冲超过上限")

// ErrInvalid 表示单个输出包累积超过 10MB 上限（对应上游 -EINVAL）。
var ErrInvalid = errors.New("mpegps: 输出包累积超过上限")

// ErrAssert 表示遇到了上游会触发断言的畸形数据。官方版会丢弃这一块输入并继续，
// 调用方同样应当忽略这个错误、继续喂后面的数据。
var ErrAssert = errors.New("mpegps: 畸形数据触发断言")

// Packet 是解复用得到的一个完整的基本流包（一帧视频或一包音频）。
// Data 只在回调期间有效，需要保留请自行复制。
type Packet struct {
	// Stream 是流编号（等于 PES 的 stream_id，如 0xE0 视频、0xC0 音频）。
	Stream int
	// CodecID 是流类型（PSM 里的取值，经内容推断后可能被改写）；0 表示未知。
	CodecID int
	// Flags 含 FlagIDR、FlagPacketCorrupt。
	Flags int
	// PTS、DTS 的单位是 90kHz。
	PTS, DTS int64
	Data     []byte
}

// StreamInfo 是 PSM 变化时通知的一路流；Finish 为 true 表示这是本次通知的最后一路。
type StreamInfo struct {
	Stream  int
	CodecID int
	Finish  bool
}

// demuxState 是解复用的两个阶段：找头，或者收 PES 载荷。
type demuxState int

const (
	stateStart demuxState = iota
	stateData
)

// Demuxer 把分段到达的 PS 字节流解成基本流包。零值不可用，请用 NewDemuxer 创建；
// 同一个 Demuxer 不能被多个 goroutine 同时使用。
type Demuxer struct {
	onPacket func(Packet)
	onStream func(StreamInfo)

	psm  psm
	pkhd packHeader

	state     demuxState
	pes       *pesInfo
	pesLength int

	buffer    []byte
	bufferCap int

	start bool
	sync  bool
	ver   uint32
}

// NewDemuxer 创建解复用器。onPacket 必须非空；onStream 可以为 nil。
func NewDemuxer(onPacket func(Packet), onStream func(StreamInfo)) *Demuxer {
	return &Demuxer{
		onPacket:  onPacket,
		onStream:  onStream,
		pkhd:      packHeader{mpeg2: true},
		bufferCap: bufferInit,
		ver:       0xFFFFFFFF, // 保证第一份 PSM 一定会通知
	}
}

// emit 把内部的包回调转成对外的 Packet。
func (d *Demuxer) emit(stream uint16, codecID uint8, flags int, pts, dts int64, data []byte) {
	d.onPacket(Packet{Stream: int(stream), CodecID: int(codecID), Flags: flags, PTS: pts, DTS: dts, Data: data})
}

// notify 把当前 PSM 里的每一路流通知出去，最后一路带 Finish。
func (d *Demuxer) notify() {
	if d.onStream == nil {
		return
	}
	for i := range d.psm.count {
		s := &d.psm.streams[i]
		d.onStream(StreamInfo{Stream: int(s.pid), CodecID: int(s.codecID), Finish: i+1 >= d.psm.count})
	}
}

// findStartCode 在读取器里找下一个起始码 00 00 01，成功时位置停在 01 之后。
func findStartCode(r *reader) bool {
	zeros := 0
	for {
		v := r.read8()
		if r.bad {
			return false
		}
		if v == 0x01 && zeros >= 2 {
			return true
		}
		if v != 0 {
			zeros = 0
		} else {
			zeros++
		}
	}
}

// findPESStart 用于长度为 0 的视频 PES（海康设备）：从当前位置往后找下一个 pack 起始码
// （00 00 01 BA），返回载荷长度；找不到返回 -1，读取位置保持不变。
func findPESStart(r *reader) int {
	origin := r.tell()
	for !r.bad {
		if !findStartCode(r) {
			break
		}
		offset := r.tell()
		if r.read8() == sidPack && !r.bad {
			r.seek(origin)
			return offset - origin - 3
		}
		r.seek(offset)
	}
	r.seek(origin)
	return -1
}

// syncProbe 检查 pack header 后面是不是紧跟下一个起始码。
func syncProbe(r *reader) int {
	if r.tryRead(3) == 0x000001 {
		return parseOK
	}
	if r.tell()+3 > r.length() {
		return needMore
	}
	return invalid
}

// guessStream 为 PSM 里没有的视频流（stream_id 0xE0~0xEF）新建一路类型未知的流，
// 之后按内容推断 H.264/H.265；找不到返回 nil。
func (d *Demuxer) guessStream(sid uint8) *pesInfo {
	m := &d.psm
	for i := range m.count {
		if m.streams[i].sid == sid {
			return &m.streams[i]
		}
	}
	if m.count < maxStreams && sid >= 0xE0 && sid <= 0xEF {
		s := &m.streams[m.count]
		s.pid, s.codecID = uint16(sid), StreamReserved
		m.count++
		return s
	}
	return nil
}

// skipPES 跳过不认识的 PES：音视频、私有流 1、扩展流直接按长度跳过；
// 其他情况退回一个字节，等下一个 pack 起始码重新同步。
func (d *Demuxer) skipPES(r *reader, v byte) int {
	if (v >= 0xC0 && v <= 0xEF) || v == sidPrivate1 || v == sidExtend {
		r.skip(int(r.read16()))
		if r.bad {
			return needMore
		}
		return parseOK
	}
	r.seek(r.tell() - 1)
	must(!r.bad)
	d.sync = false
	return parseOK
}

// handlePSM 读 PSM，流的数量或版本变了就通知。
func (d *Demuxer) handlePSM(r *reader) int {
	n := d.psm.count
	res := readPSM(&d.psm, r)
	if n != d.psm.count || d.ver != d.psm.ver {
		d.notify()
	}
	d.ver = d.psm.ver
	return res
}

// header 在读取器里依次处理起始码，直到遇到一个可以开始收载荷的 PES（状态切到 stateData）、
// 数据不够或数据读完。返回已经处理完的字节数（下一次从这里继续）。
func (d *Demuxer) header(r *reader) int {
	off := r.tell()
	for ; findStartCode(r); off = r.tell() {
		v := r.read8()
		if r.bad {
			break
		}
		if !d.sync && v != sidPack {
			r.seek(r.tell() - 1)
			must(!r.bad)
			continue // 还没同步，等 00 00 01 BA
		}
		if r.tryRead(3)&0xFFFFFF == 0x000001 {
			continue // 海康 H.265：00 00 01 BA 后面直接又是起始码
		}
		res, done := d.handleCode(r, v, off)
		if done {
			return res
		}
		if res == needMore {
			break
		}
	}
	return off
}

// handleCode 处理一个起始码。done 为 true 时 res 是 header 要返回的字节数；
// 否则 res 是本次处理结果（needMore 时 header 停止解析，invalid 时继续找下一个起始码）。
func (d *Demuxer) handleCode(r *reader, v byte, off int) (res int, done bool) {
	switch v {
	case sidPack:
		res = readPackHeader(&d.pkhd, r)
		if res == parseOK {
			res = syncProbe(r)
		}
		d.start = d.start || res == parseOK
		d.sync = res == parseOK
	case sidSystem:
		res = readSystemHeader(r)
	case sidEnd:
		res = parseOK
	case sidPSM:
		res = d.handlePSM(r)
	case sidPSD:
		res = readPSD(r)
	case sidPrivate2, sidECM, sidEMM, sidDSMCC, sidH222E, sidPadding:
		r.skip(int(r.read16()))
		res = parseOK
		if r.bad {
			res = needMore
		}
	default:
		return d.handleStream(r, v, off)
	}
	return res, false
}

// handleStream 处理媒体流的 PES 头：头读好后切到 stateData 开始收载荷。
func (d *Demuxer) handleStream(r *reader, v byte, off int) (res int, done bool) {
	p := d.guessStream(v)
	if p == nil {
		return d.skipPES(r, v), false
	}
	p.sid = v
	if d.pkhd.mpeg2 {
		res = readPESHeader(p, r)
	} else {
		res = readPESHeaderMPEG1(p, r)
	}
	if res != parseOK {
		return res, false
	}
	if p.length == 0 && v >= 0xE0 && v <= 0xEF {
		// 海康设备的视频 PES 长度为 0：载荷一直到下一个 pack 起始码。
		n := findPESStart(r)
		if n == -1 {
			return off, true
		}
		p.length = uint32(n)
	}
	d.pes = p
	d.pesLength = 0
	d.state = stateData
	return r.tell(), true
}

// stash 把没处理完的数据存进暂存缓冲，等下一块数据到达后合并处理。
func (d *Demuxer) stash(data []byte) error {
	if len(d.buffer)+len(data) > d.bufferCap {
		if len(d.buffer)+len(data) > bufferMax {
			return ErrTooBig
		}
		d.bufferCap = len(d.buffer) + len(data) + bufferInc
	}
	d.buffer = append(d.buffer, data...)
	return nil
}

// consumePES 把一段 PES 载荷交给包拼装逻辑，返回用掉的字节数。
func (d *Demuxer) consumePES(data []byte) (consume int, err error) {
	p := d.pes
	p.flags = 0
	if p.dataAlignment {
		p.flags = FlagIDR
	}
	err = pesPacket(p, data, &consume, d.start, d.emit)
	d.start = false
	return consume, err
}

// Input 输入一块 PS 数据（可以在任意位置切开），成功时返回 len(data)，没处理完的部分已存进内部缓冲。
// 出错时返回 0 和错误：ErrInvalid 会清空内部缓冲并回到找头状态（丢弃正在处理的数据）；
// ErrTooBig 表示暂存缓冲满了，状态保持原样；ErrAssert 表示遇到畸形数据，这一块被丢弃，
// 内部状态保持异常发生时的样子，后面的数据可以继续输入。
func (d *Demuxer) Input(data []byte) (n int, err error) {
	defer func() {
		if e := recover(); e != nil {
			if _, ok := e.(assertFailure); !ok {
				panic(e)
			}
			n, err = 0, ErrAssert
		}
	}()
	for i := 0; i < len(data); {
		var perr error
		if d.state == stateStart {
			var finished bool
			i, finished, err = d.inputStart(data, i)
			if err != nil {
				return 0, err
			}
			if finished {
				return len(data), nil
			}
			continue
		}
		i, perr = d.inputData(data, i)
		if perr != nil {
			d.state = stateStart // 出错后跳过这一段，重新找起始码
			d.buffer = d.buffer[:0]
			return 0, perr
		}
	}
	return len(data), nil
}

// inputStart 在找头阶段处理 data[i:]（连同暂存缓冲），返回新的 i。
// finished 为 true 表示剩余数据已经全部存进暂存缓冲，本次输入结束。
func (d *Demuxer) inputStart(data []byte, i int) (next int, finished bool, err error) {
	r := newReader(d.buffer, data[i:])
	used := d.header(r)
	must(used <= len(d.buffer)+len(data)-i)
	switch {
	case used >= len(d.buffer):
		i += used - len(d.buffer)
		d.buffer = d.buffer[:0]
	case used > 0:
		d.buffer = d.buffer[:copy(d.buffer, d.buffer[used:])]
	}
	if d.state == stateStart && i < len(data) {
		if err := d.stash(data[i:]); err != nil {
			return i, false, err
		}
		return i, true, nil
	}
	return i, false, nil
}

// inputData 在收载荷阶段处理：先用暂存缓冲里的数据，再用新数据，返回新的 i。
// 返回的错误来自最后一次包拼装（与官方一致：前一次的错误会被后一次覆盖）。
func (d *Demuxer) inputData(data []byte, i int) (next int, err error) {
	must(d.pes != nil && d.pesLength <= int(d.pes.length))
	if len(d.buffer) > 0 {
		err = d.feedBuffer()
	}
	if d.state != stateData {
		return i, err
	}
	need := int(d.pes.length) - d.pesLength
	rest := len(data) - i
	if rest >= need {
		consume, e := d.consumePES(data[i : i+need])
		d.pesLength, d.start, d.state = 0, false, stateStart
		return i + consume, e
	}
	consume, e := d.consumePES(data[i:])
	d.afterPartial(consume, rest)
	return i + consume, e
}

// feedBuffer 把暂存缓冲里的数据交给当前 PES：够一个完整载荷就收完并回到找头阶段，
// 不够就先全部喂进去，等新数据。
func (d *Demuxer) feedBuffer() error {
	need := int(d.pes.length) - d.pesLength
	if len(d.buffer) >= need {
		consume, err := d.consumePES(d.buffer[:need])
		d.buffer = d.buffer[:copy(d.buffer, d.buffer[consume:])]
		d.pesLength, d.start, d.state = 0, false, stateStart
		return err
	}
	consume, err := d.consumePES(d.buffer)
	d.afterPartial(consume, len(d.buffer))
	d.buffer = d.buffer[:0]
	return err
}

// afterPartial 在只喂入了部分载荷之后更新状态：全部被接收就继续等这个 PES 的后续数据，
// 否则（上游因视频数据里夹着 pack 起始码只接收了一部分）放弃当前 PES，回到找头阶段。
func (d *Demuxer) afterPartial(consume, fed int) {
	if consume == fed {
		d.pesLength += fed
		return
	}
	d.pesLength, d.start, d.state = 0, false, stateStart
}
