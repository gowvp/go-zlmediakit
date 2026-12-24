package rtp

import (
	"bytes"
	"strconv"
	"testing"
	"unsafe"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestPacketSizeMakerMatchesReal verifies every per-packet accounting result equals
// actual RTP packetization (fragment boundaries, H26x pending frames and params, codec lengths).
// TestPacketSizeMakerMatchesReal 将只统计包长度的路径与真实分包结果逐项对照。
// 允许超长：多个不同编码的真实分包和仅统计路径逐项对照。
func TestPacketSizeMakerMatchesReal(t *testing.T) {
	type oldPacket struct {
		Data       []byte
		SampleRate uint32
		Type       media.TrackType
		NtpStamp   uint64
		KeyStart   bool
	}
	if strconv.IntSize == 64 && unsafe.Sizeof(Packet{}) != unsafe.Sizeof(oldPacket{}) {
		t.Fatal("统计字段增加了64位实际RTP包大小")
	}
	type codecCase struct {
		name        string
		makeEncoder func(*Maker, VideoOptions) (func(media.Frame) []*Packet, func() []*Packet)
		frames      []media.Frame
	}
	h264 := func(typ byte, n int) media.Frame {
		return media.Frame{Codec: media.CodecH264, Data: append([]byte{typ}, bytes.Repeat([]byte{0x80}, n)...)}
	}
	h265 := func(typ byte, n int) media.Frame {
		return media.Frame{Codec: media.CodecH265, Data: append([]byte{typ << 1, 1}, bytes.Repeat([]byte{0x80}, n)...)}
	}
	audio := func(codec media.CodecID, n int) media.Frame {
		return media.Frame{Codec: codec, Data: bytes.Repeat([]byte{0x80}, n)}
	}
	cases := []codecCase{
		{"h264", func(m *Maker, opt VideoOptions) (func(media.Frame) []*Packet, func() []*Packet) {
			e := NewH264Encoder(m, opt)
			return e.Input, e.Flush
		}, []media.Frame{h264(7, 24), h264(8, 8), h264(5, 10000), h264(1, 25), h264(1, 1190), h264(1, 2050)}},
		{"h265", func(m *Maker, opt VideoOptions) (func(media.Frame) []*Packet, func() []*Packet) {
			e := NewH265Encoder(m, opt)
			return e.Input, e.Flush
		}, []media.Frame{h265(32, 24), h265(33, 24), h265(34, 8), h265(19, 10000), h265(1, 23), h265(1, 1188)}},
		{"aac", func(m *Maker, _ VideoOptions) (func(media.Frame) []*Packet, func() []*Packet) {
			return NewAACEncoder(m).Input, nil
		}, []media.Frame{audio(media.CodecAAC, 64), audio(media.CodecAAC, 4000)}},
		{"g711a", func(m *Maker, _ VideoOptions) (func(media.Frame) []*Packet, func() []*Packet) {
			return NewG711Encoder(m, 8000, 1, 16).Input, nil
		}, []media.Frame{audio(media.CodecG711A, 80), audio(media.CodecG711A, 80), audio(media.CodecG711A, 640)}},
		{"g711u", func(m *Maker, _ VideoOptions) (func(media.Frame) []*Packet, func() []*Packet) {
			return NewG711Encoder(m, 8000, 1, 16).Input, nil
		}, []media.Frame{audio(media.CodecG711U, 320)}},
		{"opus", func(m *Maker, _ VideoOptions) (func(media.Frame) []*Packet, func() []*Packet) {
			return NewOpusEncoder(m).Input, nil
		}, []media.Frame{audio(media.CodecOpus, 120), audio(media.CodecOpus, 2500)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, mtu := range []int{600, 1200} {
				for _, opt := range []VideoOptions{{StapA: true}, {StapA: false, LowLatency: true}} {
					cfg := MakerConfig{MTU: mtu, SampleRate: 90000, PayloadType: 96}
					m, err := NewMaker(cfg)
					if err != nil {
						t.Fatal(err)
					}
					size, err := NewPacketSizeMaker(cfg)
					if err != nil {
						t.Fatal(err)
					}
					realEncoder, realFlush := tc.makeEncoder(m, opt)
					sizeEncoder, sizeFlush := tc.makeEncoder(size, opt)
					check := func(real, measured []*Packet) {
						if len(real) != len(measured) {
							t.Fatalf("数量差异%d/%d", len(real), len(measured))
						}
						for i, p := range real {
							c := measured[i]
							if c.Data != nil || c.WireSize() != len(p.Data) || p.WireSize() != len(p.Data) || c.Type != p.Type || c.NtpStamp != p.NtpStamp || c.KeyStart != p.KeyStart || c.SampleRate != p.SampleRate {
								t.Fatalf("第%d包统计不一致，真实%d 统计%d", i, len(p.Data), c.WireSize())
							}
						}
					}
					for i, f := range tc.frames {
						f.DTS = uint64(100 + i*40)
						check(realEncoder(f), sizeEncoder(f))
					}
					if realFlush != nil {
						check(realFlush(), sizeFlush())
					}
				}
			}
		})
	}
}
