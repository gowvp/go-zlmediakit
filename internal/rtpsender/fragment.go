package rtpsender

import (
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// fragmentEncoder 按官方 CommonRtpEncoder 把一帧切成多个 RTP 包（marker 只在最后一包置位）。
type fragmentEncoder struct {
	maker *rtp.Maker
}

// newFragmentEncoder 创建分片打包器；ssrc 为字符串形式，和官方 stoll 一致。
func newFragmentEncoder(ssrcStr string, pt uint8, mtu int, sampleRate uint32) (*fragmentEncoder, error) {
	ssrc, err := parseSSRC(ssrcStr)
	if err != nil {
		return nil, err
	}
	m, err := rtp.NewMaker(rtp.MakerConfig{
		PayloadType: pt,
		SSRC:        ssrc,
		MTU:         mtu,
		SampleRate:  sampleRate,
	})
	if err != nil {
		return nil, err
	}
	return &fragmentEncoder{maker: m}, nil
}

// encode 把一帧有效负载打成 RTP 包列表；stampMS 为毫秒时间戳。
func (f *fragmentEncoder) encode(typ media.TrackType, payload []byte, key bool, stampMS uint64) []*rtp.Packet {
	max := f.maker.MaxSize()
	var out []*rtp.Packet
	remain := len(payload)
	off := 0
	for remain > 0 {
		n := max
		mark := false
		if remain <= max {
			n, mark = remain, true
		}
		out = append(out, f.maker.Make(typ, payload[off:off+n], mark, stampMS))
		off += n
		remain -= n
		key = false
	}
	return out
}
