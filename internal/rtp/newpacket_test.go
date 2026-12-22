package rtp

import (
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestNewPacket 检查包装出的交织前缀、通道号、采样率、时间戳换算，以及不带采样率时不算绝对时间。
func TestNewPacket(t *testing.T) {
	rtpData := []byte{0x80, 96, 0, 1, 0, 0, 0x2c, 0x10, 1, 2, 3, 4, 9, 9}
	cases := []struct {
		name    string
		typ     media.TrackType
		rate    uint32
		channel byte
		ntp     uint64
	}{
		{"视频", media.TrackVideo, 90000, 0, 11280 * 1000 / 90000},
		{"音频", media.TrackAudio, 8000, 2, 11280 * 1000 / 8000},
		{"无采样率", media.TrackAudio, 0, 2, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := NewPacket(c.typ, c.rate, rtpData)
			if p.Data[0] != '$' || p.Data[1] != c.channel || int(p.Data[2])<<8|int(p.Data[3]) != len(rtpData) {
				t.Fatalf("交织前缀错误 %v", p.Data[:4])
			}
			if string(p.RTP()) != string(rtpData) || p.Type != c.typ || p.SampleRate != c.rate {
				t.Fatalf("内容或元数据错误 %+v", p)
			}
			if p.Stamp() != 11280 || p.NtpStamp != c.ntp {
				t.Fatalf("时间戳错误 stamp=%d ntp=%d", p.Stamp(), p.NtpStamp)
			}
		})
	}
}
