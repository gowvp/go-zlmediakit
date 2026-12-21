package webrtc

import (
	"encoding/binary"

	pionrtp "github.com/pion/rtp"
)

const (
	// nalStapA 和 nalFuA 是 RTP 负载里的聚合包与分片类型，小于 24 的是单个 NAL。
	nalStapA = 24
	nalFuA   = 28
	// nalMaxSingle 是单个 NAL 类型号的上限（不含），24 及以上是聚合或分片等特殊类型。
	nalMaxSingle = 24
	// nalNonIDR 到 nalPartitionC 是官方版认为可能含 B 片的 NAL 类型：非 IDR 片和三种数据分区。
	nalNonIDR     = 1
	nalPartitionC = 4
	// sliceB 和 sliceB1 是 slice_type 里 B 片的两个取值（6 是「整帧都是 B」的写法）。
	sliceB  = 1
	sliceB1 = 6
	// maxSliceType 是合法 slice_type 的最大值，超出按官方版当作无效值处理。
	maxSliceType = 9
	// seqGapLimit 是官方版重写序号前允许的序号领先量，超过才重写。
	seqGapLimit = 4
)

// bFrameFilter 是单个 WebRTC 播放会话里的 H.264 B 帧过滤器，
// 状态只属于会话，因此不加锁，由写入该会话的同一个循环串行调用。
type bFrameFilter struct {
	lastSeq   uint16
	lastStamp uint32
	started   bool
}

// process 判断一个 RTP 包是否发给客户端，并按官方版规则重写序号。
// 返回 false 表示丢弃。官方版有两个对外可见的怪癖需要保留：
// 时间戳比已发出的小就丢包；序号只有在领先首包超过 4 才被重写，且重写值从首包序号开始逐包加一。
func (f *bFrameFilter) process(pkt *pionrtp.Packet) bool {
	if isBFramePacket(pkt.Payload) {
		return false
	}
	if !f.started {
		f.started = true
		f.lastSeq, f.lastStamp = pkt.SequenceNumber, pkt.Timestamp
	}
	if pkt.Timestamp < f.lastStamp {
		return false
	}
	f.lastStamp = pkt.Timestamp
	if int(pkt.SequenceNumber) > int(f.lastSeq)+seqGapLimit {
		f.lastSeq++
		pkt.SequenceNumber = f.lastSeq
	}
	return true
}

// isBFramePacket 按负载的 NAL 类型分流判断是否含 B 片：单包、STAP-A、FU-A 三种。
func isBFramePacket(payload []byte) bool {
	if len(payload) < 1 {
		return false
	}
	switch typ := payload[0] & 0x1f; {
	case typ == nalStapA:
		return stapAHasB(payload)
	case typ == nalFuA:
		return fuAStartIsB(payload)
	case typ < nalMaxSingle:
		return nalIsB(typ, payload[1:])
	}
	return false
}

// stapAHasB 遍历聚合包里的每个 NAL，任何一个是 B 片整包就丢弃。
// 长度字段越界或为零时官方版直接放行整包，这里照旧。
func stapAHasB(payload []byte) bool {
	for off := 1; off+2 <= len(payload); {
		size := int(binary.BigEndian.Uint16(payload[off:]))
		off += 2
		if off+size > len(payload) || size < 1 {
			return false
		}
		if typ := payload[off] & 0x1f; typ < nalMaxSingle && nalIsB(typ, payload[off+1:off+size]) {
			return true
		}
		off += size
	}
	return false
}

// fuAStartIsB 只看 FU-A 的起始片：后续片没有 slice 头，官方版不识别也不跟踪，
// 因此起始片被丢后，后续片仍会发出。
func fuAStartIsB(payload []byte) bool {
	if len(payload) < 2 || payload[1]&0x80 == 0 {
		return false
	}
	return nalIsB(payload[1]&0x1f, payload[2:])
}

// nalIsB 对可能含 B 片的 NAL 类型读出 slice_type，判断是否为 B。data 不含 NAL 头。
func nalIsB(typ byte, data []byte) bool {
	if len(data) < 1 || typ < nalNonIDR || typ > nalPartitionC {
		return false
	}
	pos := 0
	expGolomb(data, &pos) // first_mb_in_slice 不参与判断，只需要跳过
	st := expGolomb(data, &pos)
	if st < 0 || st > maxSliceType {
		return false
	}
	return st == sliceB || st == sliceB1
}

// expGolomb 读一个无符号指数哥伦布数并推进位置。
// 起始位置已经到末尾时返回 -1；中途读到末尾则缺的位按 0 算，这是官方版的取值方式。
// 前导零过多会让官方版的 int 溢出，这里按溢出后的无效值（-1）处理，结果同样不会被当成 B 片。
func expGolomb(data []byte, pos *int) int {
	total := len(data) * 8
	if *pos >= total {
		return -1
	}
	zeros := 0
	for *pos < total {
		bit := data[*pos/8] >> (7 - *pos%8) & 1
		*pos++
		if bit == 1 {
			break
		}
		zeros++
	}
	if zeros > 30 {
		return -1
	}
	val := 1<<zeros - 1
	for i := range zeros {
		if *pos < total {
			val += int(data[*pos/8]>>(7-*pos%8)&1) << (zeros - i - 1)
			*pos++
		}
	}
	return val
}
