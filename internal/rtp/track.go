package rtp

import (
	"encoding/binary"
	"errors"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// headerSize 是 RTP 固定头的长度。
	headerSize = 12
	// rtpVersion 是唯一接受的 RTP 版本号。
	rtpVersion = 2
	// tcpHeaderSize 是交织模式（RTP over TCP）的 4 字节前缀：'$'、通道号、两字节长度。
	tcpHeaderSize = 4
	// noPayloadType 表示还没有锁定 payload type。
	noPayloadType = 0xFF
	// ssrcSwitchGuard 是 SSRC 切换的保护时间：锁定的 SSRC 在这段时间内还有包到达，
	// 就认为存在多路 RTP，忽略 SSRC 不同的包；超过后才切换到新的 SSRC。
	ssrcSwitchGuard = 3 * time.Second
	// DefaultMaxSizeKB 对应 rtp.rtpMaxSize 的默认值（单位 KB）：超过的 RTP 包直接丢弃。
	DefaultMaxSizeKB = 10
)

// ErrBadRTP 表示 RTP 报文本身非法（长度不足、头部声明的长度超出报文、有效负载为负），
// 官方版对这类报文抛异常并断开会话，所以和「悄悄丢弃」区分开。
var ErrBadRTP = errors.New("rtp: bad packet")

// badRTP 返回带具体原因的 ErrBadRTP；原因文字和官方的异常信息一致。
func badRTP(reason string) error { return &badRTPError{reason: reason} }

// badRTPError 是带原因文字的 ErrBadRTP。
type badRTPError struct{ reason string }

// Error 返回原因文字。
func (e *badRTPError) Error() string { return e.reason }

// Is 让 errors.Is(err, ErrBadRTP) 对所有 badRTPError 成立。
func (e *badRTPError) Is(target error) bool { return target == ErrBadRTP }

// Packet 是通过校验、通常已加上 4 字节交织前缀的 RTP 包。
type Packet struct {
	// Data 是 4 字节前缀加原始 RTP 报文；仅共享载荷模式下是不可变RTP负载。
	Data []byte
	// SampleRate 是时间戳基准时钟（视频 90000，音频是采样率）。
	SampleRate uint32
	sizeOrSSRC uint32 // Data==nil 的统计模式为交织字节数；shared.enabled 模式为会话SSRC。
	Type       media.TrackType
	// NtpStamp 是 RTP 时间戳折算出的 NTP 毫秒时间。
	NtpStamp uint64
	// KeyStart 表示这是关键帧的第一个包。H.264、H.265 打包器会延后一帧出包，
	// 出包时才知道属于哪一帧，所以由打包器带出，不能用当前输入帧推断。
	KeyStart bool
	shared   sharedPacketHeader // WebRTC 共享负载时的独立头部，零值表示普通网络包。
}

// WireSize 返回包含4字节TCP交织头的长度。只统计模式没有网络负载，不能发送该Packet。
func (p *Packet) WireSize() int {
	if p.shared.enabled {
		return tcpHeaderSize + headerSize + len(p.Data)
	}
	if p.Data != nil {
		return len(p.Data)
	}
	return int(p.sizeOrSSRC)
}

// RTP 返回去掉交织前缀的原始 RTP 报文。
func (p *Packet) RTP() []byte {
	if p.shared.enabled {
		// 调用方需要连续报文时才物化；WebRTC 直接使用独立头部和共享负载。
		data := make([]byte, headerSize+len(p.Data))
		data[0] = rtpVersionByte
		data[1] = p.shared.payloadType
		if p.shared.marker {
			data[1] |= markBit
		}
		binary.BigEndian.PutUint16(data[2:], p.shared.seq)
		binary.BigEndian.PutUint32(data[4:], p.Stamp())
		binary.BigEndian.PutUint32(data[8:], p.sizeOrSSRC)
		copy(data[headerSize:], p.Data)
		return data
	}
	return p.Data[tcpHeaderSize:]
}

// Seq 返回 RTP 序号。
func (p *Packet) Seq() uint16 {
	if p.shared.enabled {
		return p.shared.seq
	}
	return binary.BigEndian.Uint16(p.Data[tcpHeaderSize+2:])
}

// Stamp 返回 RTP 时间戳。
func (p *Packet) Stamp() uint32 {
	if p.shared.enabled {
		return uint32(p.NtpStamp * uint64(p.SampleRate) / msPerSecond)
	}
	return binary.BigEndian.Uint32(p.Data[tcpHeaderSize+4:])
}

// SSRC 返回同步源标识。
func (p *Packet) SSRC() uint32 {
	if p.shared.enabled {
		return p.sizeOrSSRC
	}
	return binary.BigEndian.Uint32(p.Data[tcpHeaderSize+8:])
}

// Mark 返回 RTP 头里的 marker 位。
func (p *Packet) Mark() bool {
	if p.shared.enabled {
		return p.shared.marker
	}
	return p.Data[tcpHeaderSize+1]&0x80 != 0
}

// Payload 返回有效负载：去掉固定头、CSRC、扩展头和末尾的填充。Track 已经校验过长度，所以不会越界。
func (p *Packet) Payload() []byte {
	if p.shared.enabled {
		return p.Data
	}
	rtp := p.RTP()
	size, err := payloadSize(rtp)
	if err != nil || size <= 0 {
		return nil
	}
	end := len(rtp)
	if rtp[0]&0x20 != 0 {
		end -= int(rtp[len(rtp)-1])
	}
	return rtp[end-size : end]
}

// Track 接收一路 RTP 流：校验报文、锁定 payload type 和 SSRC、折算 NTP 时间戳，再交给 Sortor 排序后输出。
// 同一个 Track 只能由一个 goroutine 使用。
type Track struct {
	sortor     *Sortor[*Packet]
	maxSize    uint32
	now        func() time.Time
	payload    uint8
	ssrc       uint32
	ssrcAlive  time.Time
	ntp        media.NtpStamp
	disableNtp bool
	// OnBeforeSort 在报文解析成功、排序之前调用，可以为 nil。
	OnBeforeSort func(*Packet)
	// OnSorted 在包按序输出时调用，可以为 nil。
	OnSorted func(*Packet)
}

// NewTrack 创建接收轨道。maxSizeKB 对应 rtp.rtpMaxSize；now 为 nil 时用系统时钟。
func NewTrack(maxSizeKB uint32, now func() time.Time) *Track {
	if now == nil {
		now = time.Now
	}
	t := &Track{maxSize: maxSizeKB, now: now, payload: noPayloadType, ssrcAlive: now()}
	t.sortor = NewSortor(func(_ uint16, p *Packet) {
		if t.OnSorted != nil {
			t.OnSorted(p)
		}
	}, now)
	return t
}

// Sortor 返回内部的排序器，用来调整窗口参数、查看抖动缓冲大小。
func (t *Track) Sortor() *Sortor[*Packet] { return t.sortor }

// SSRC 返回当前锁定的 SSRC，还没锁定时为 0。
func (t *Track) SSRC() uint32 { return t.ssrc }

// SetPayloadType 设置期望的 payload type，之后只接受这个类型；0xFF 表示由第一个包决定。
func (t *Track) SetPayloadType(pt uint8) { t.payload = pt }

// SetNtpStamp 在收到 RTCP SR 时设置 NTP 基准。两个值都是 0 表示对端不提供 NTP（例如国标推流），
// 此后直接用 RTP 时间戳换算毫秒。
func (t *Track) SetNtpStamp(rtpStamp uint32, ntpMS uint64) {
	t.disableNtp = rtpStamp == 0 && ntpMS == 0
	if !t.disableNtp {
		t.ntp.SetNtpStamp(rtpStamp, ntpMS)
	}
}

// Clear 清空 SSRC 锁定和排序状态。payload type 的锁定保留，和官方一致。
func (t *Track) Clear() {
	t.ssrc = 0
	t.ssrcAlive = t.now()
	t.sortor.Clear()
}

// payloadSize 返回 RTP 报文的有效负载长度，头部声明的 CSRC 或扩展超出报文时返回错误。
func payloadSize(data []byte) (int, error) {
	csrc := int(data[0]&0x0F) << 2
	hasExt := data[0]&0x10 != 0
	minSize := headerSize + csrc
	if hasExt {
		minSize += 4
	}
	if len(data) < minSize {
		return 0, badRTP("invalid rtp header size")
	}
	offset := csrc
	if hasExt {
		offset += 4 + int(binary.BigEndian.Uint16(data[headerSize+csrc+2:]))<<2
	}
	padding := 0
	if data[0]&0x20 != 0 {
		padding = int(data[len(data)-1])
	}
	return len(data) - offset - padding - headerSize, nil
}

// acceptSSRC 按官方规则锁定或切换 SSRC，返回这个包是否应该被接受。
func (t *Track) acceptSSRC(ssrc uint32) bool {
	switch {
	case t.ssrc == 0:
		t.ssrc = ssrc
	case t.ssrc == ssrc:
	default:
		if t.now().Sub(t.ssrcAlive) < ssrcSwitchGuard {
			return false
		}
		t.ssrc = ssrc
	}
	t.ssrcAlive = t.now()
	return true
}

// Input 校验并接收一个 RTP 报文。返回 (nil, nil) 表示报文被忽略（超大、采样率为 0、版本不对、
// payload type 或 SSRC 不匹配）；返回 ErrBadRTP 表示报文本身非法。
func (t *Track) Input(typ media.TrackType, sampleRate int, data []byte) (*Packet, error) {
	return t.input(typ, sampleRate, data, nil)
}

// InputOwnedInterleaved 接收一个完整独占的交织帧，验证RTP后接管底层字节。
// 调用者不再修改或复用帧；通道号会按原有规范化规则重写。
func (t *Track) InputOwnedInterleaved(typ media.TrackType, sampleRate int, frame []byte) (*Packet, error) {
	if len(frame) < tcpHeaderSize || frame[0] != '$' || int(binary.BigEndian.Uint16(frame[2:4])) != len(frame)-tcpHeaderSize {
		return nil, badRTP("invalid interleaved frame")
	}
	return t.input(typ, sampleRate, frame[tcpHeaderSize:], frame)
}

// input 共用RTP验证、SSRC锁定及排序，仅按所有权选择复制或接管。
func (t *Track) input(typ media.TrackType, sampleRate int, data, owned []byte) (*Packet, error) {
	if len(data) < headerSize {
		return nil, badRTP("rtp size less than 12")
	}
	if uint64(len(data)) > 1024*uint64(t.maxSize) || sampleRate == 0 || data[0]>>6 != rtpVersion {
		return nil, nil
	}
	size, err := payloadSize(data)
	if err != nil {
		return nil, err
	}
	if size < 0 {
		return nil, badRTP("invalid rtp payload size")
	}
	pt := data[1] & 0x7F
	if t.payload == noPayloadType {
		t.payload = pt
	} else if pt != t.payload {
		return nil, nil
	}
	if !t.acceptSSRC(binary.BigEndian.Uint32(data[8:])) {
		return nil, nil
	}
	p := t.newPacket(typ, uint32(sampleRate), data, owned)
	if t.OnBeforeSort != nil {
		t.OnBeforeSort(p)
	}
	t.sortor.Input(p.Seq(), p)
	return p, nil
}

// NewPacket 给一个原始 RTP 报文加上 4 字节交织前缀，NTP 时间戳按 RTP 时间戳和采样率直接折算。
// 拉流代理直通原始包时，包没有经过排序器，用它生成可以直接写进播放环的包。
func NewPacket(typ media.TrackType, rate uint32, data []byte) *Packet {
	buf := make([]byte, tcpHeaderSize+len(data))
	buf[0] = '$'
	buf[1] = byte(2 * int(typ))
	binary.BigEndian.PutUint16(buf[2:], uint16(len(data)))
	copy(buf[tcpHeaderSize:], data)
	return packetFromStorage(typ, rate, buf)
}

// packetFromStorage 用已独占的存储构造标准交织RTP包，规范化通道并折算时间戳。
func packetFromStorage(typ media.TrackType, rate uint32, buf []byte) *Packet {
	buf[1] = byte(2 * int(typ))
	p := &Packet{Data: buf, SampleRate: rate, Type: typ}
	if rate > 0 {
		p.NtpStamp = uint64(p.Stamp()) * 1000 / uint64(rate)
	}
	return p
}

// newPacket 加上 4 字节交织前缀并折算 NTP 时间戳。
func (t *Track) newPacket(typ media.TrackType, rate uint32, data, owned []byte) *Packet {
	var p *Packet
	if owned != nil {
		p = packetFromStorage(typ, rate, owned)
	} else {
		p = NewPacket(typ, rate, data)
	}
	if !t.disableNtp {
		p.NtpStamp = t.ntp.NtpStamp(p.Stamp(), rate)
	}
	return p
}
