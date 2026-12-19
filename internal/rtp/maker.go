package rtp

import (
	"encoding/binary"
	"errors"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// minMTU 是 Maker 接受的最小 MTU（含 12 字节 RTP 头）。再小的值没有实际意义，
	// 还会让分片算出的单包有效负载长度为零或负数。
	minMTU = 32
	// maxMTU 是 Maker 接受的最大 MTU。RTP over TCP 的交织前缀只有两字节长度，
	// 留出 STAP-A 等封装的额外字节后，MTU 不能超过 65535 减去这些余量。
	maxMTU = 65000
	// rtpVersionByte 是 RTP 头第一个字节：版本 2，没有填充、扩展和 CSRC。
	rtpVersionByte = 0x80
	// markBit 是 RTP 头第二个字节里的 marker 位。
	markBit = 0x80
	// msPerSecond 用来把毫秒时间戳换算成 RTP 时钟刻度。
	msPerSecond = 1000
)

// ErrBadMTU 表示 MTU 不在允许范围内。
var ErrBadMTU = errors.New("rtp: MTU 超出范围")

// MakerConfig 是一路 RTP 发送流的固定参数。
type MakerConfig struct {
	// PayloadType 是 RTP 头里的负载类型。
	PayloadType uint8
	// SSRC 是同步源标识。
	SSRC uint32
	// MTU 是单个 RTP 包的最大字节数（含 12 字节 RTP 头），对应 rtp.videoMtuSize、rtp.audioMtuSize。
	MTU int
	// SampleRate 是时间戳时钟频率。
	SampleRate uint32
	// Interleaved 是 RTP over TCP 时的交织通道号。
	Interleaved uint8
	// Seq 是第一个包的序号。
	Seq uint16
}

// Maker 给一路 RTP 流生成带头的包：负责序号递增、负载类型、SSRC 和时间戳换算，
// 各编码的打包器只管把负载切好交给它。同一个 Maker 只能由一个 goroutine 使用。
type Maker struct {
	cfg MakerConfig
	seq uint16
}

// NewMaker 创建 Maker；MTU 超出范围时返回 ErrBadMTU。
func NewMaker(cfg MakerConfig) (*Maker, error) {
	if cfg.MTU < minMTU || cfg.MTU > maxMTU {
		return nil, ErrBadMTU
	}
	return &Maker{cfg: cfg, seq: cfg.Seq}, nil
}

// MaxSize 返回单个包有效负载的最大长度（MTU 减去 RTP 头）。
func (m *Maker) MaxSize() int { return m.cfg.MTU - headerSize }

// Make 用 payload 生成一个 RTP 包。stampMS 是毫秒时间戳，按采样率换算成 RTP 时间戳（整数除法，向下取整）；
// 返回的包带 4 字节交织前缀，NtpStamp 记毫秒时间戳。payload 会被复制。
func (m *Maker) Make(typ media.TrackType, payload []byte, mark bool, stampMS uint64) *Packet {
	data := make([]byte, tcpHeaderSize+headerSize+len(payload))
	size := headerSize + len(payload)
	data[0] = '$'
	data[1] = m.cfg.Interleaved
	binary.BigEndian.PutUint16(data[2:], uint16(size))
	h := data[tcpHeaderSize:]
	h[0] = rtpVersionByte
	h[1] = m.cfg.PayloadType
	if mark {
		h[1] |= markBit
	}
	binary.BigEndian.PutUint16(h[2:], m.seq)
	m.seq++
	binary.BigEndian.PutUint32(h[4:], uint32(stampMS*uint64(m.cfg.SampleRate)/msPerSecond))
	binary.BigEndian.PutUint32(h[8:], m.cfg.SSRC)
	copy(h[headerSize:], payload)
	return &Packet{Data: data, SampleRate: m.cfg.SampleRate, Type: typ, NtpStamp: stampMS}
}
