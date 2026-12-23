package media

import (
	"encoding/hex"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
)

// raceTracks 是每种轨道重复创建的次数，raceRounds 是每条轨道的写入轮数。
// 有的参数只在第一次解析成功时写一次（比如 MPEG-2 序列头、MP3 帧头），所以每种轨道要新建多条，
// 让「写」和「读」在每条轨道上都有机会交错，一次运行就能抓到没加锁的字段。
const (
	raceTracks = 1000
	raceRounds = 30
)

// raceAACConfig 是 AAC-LC、44100Hz、双声道的 AudioSpecificConfig；AAC 用例从空配置起步，靠 ADTS 头和 SetExtraData 学到它。
var raceAACConfig = []byte{0x12, 0x10}

// 并发用例用到的各编码关键帧样本，数值都是能让轨道学到参数的最小合法数据。
const (
	// raceAV1Key 是 libaom 2560×1440 的真关键帧（带时间分隔符和序列头），来自上游 test_av1_rtmp。
	raceAV1Key = "12000a0c00000062ea7fecfb95f200803233100085a000008000200c58f6de6dde4989ff832ffe1dbcaea584f44d6e528c552631c8ae61c48bc4561172a7963fac64cd2d7d"
	// raceAV1Config 是和上面关键帧配套的 av1C。
	raceAV1Config = "810c0c000a0c00000062ea7fecfb95f20080"
	// raceVP9Key 是 profile 0、640×360 的 VP9 关键帧头，补零到 10 字节。
	raceVP9Key = "8249834240" + "27f01670" + "00"
	// raceMP2VKey 是带序列头（640×480、25fps）和 I 帧图像头的 MPEG-2 视频数据。
	raceMP2VKey = "000001b3" + "2801e003" + "00000100" + "0008" + "00"
	// raceJPEGSOF 是带 SOF0 的 JPEG 数据，尺寸 640×480。
	raceJPEGSOF = "ffd8" + "ffc0" + "0011" + "08" + "01e0" + "0280" + "03"
)

// raceParamCodecs 是写入样本必须能学到宽高的编码；H.264、H.265 的样本是占位参数集，不要求解析出宽高。
var raceParamCodecs = []CodecID{CodecVP8, CodecVP9, CodecAV1, CodecMP2V, CodecJPEG}

// raceHex 把十六进制样本转成字节，样本写错时直接让用例失败。
func raceHex(t *testing.T, s string) []byte {
	t.Helper()
	p, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// raceFrames 返回一轮写入用的帧：H.264、H.265 是参数集加关键帧加普通帧，其余编码按各自的关键帧样本构造。
func raceFrames(t *testing.T, codec CodecID, round int) []Frame {
	dts := uint64((round + 1) * 40)
	nal := func(header byte, body ...byte) Frame {
		return Frame{Codec: codec, DTS: dts, PTS: dts, Prefix: 4, Data: append([]byte{0, 0, 0, 1, header}, body...)}
	}
	raw := func(data []byte) []Frame {
		return []Frame{{Codec: codec, DTS: dts, PTS: dts, Data: data}}
	}
	switch codec {
	case CodecH264:
		return []Frame{nal(0x67, 0x42, 0xc0, 0x0a, 0xd9, 0x04, 0x7b), nal(0x68, 0xcb, 0x83, 0xcb, 0x20), nal(0x65, 0x88, 1, 2, 3), nal(0x41, 0x9a, 1, 2, 3)}
	case CodecH265:
		return []Frame{nal(0x40, 1, 0x0c, 1), nal(0x42, 1, 1, 0x60), nal(0x44, 1, 0xc0), nal(0x26, 1, 0xaf, 1, 2, 3)}
	case CodecVP8:
		return raw([]byte{0x00, 0, 0, 0x9d, 0x01, 0x2a, 0x80, 0x02, 0xe0, 0x01})
	case CodecVP9:
		return raw(raceHex(t, raceVP9Key))
	case CodecAV1:
		return raw(raceHex(t, raceAV1Key))
	case CodecMP2V:
		return raw(raceHex(t, raceMP2VKey))
	case CodecMP3:
		return raw([]byte{0xff, 0xfb, 0x90, 0x00, 1, 2, 3, 4})
	case CodecMP2A:
		return raw([]byte{0xff, 0xfd, 0x90, 0x00, 1, 2, 3, 4})
	case CodecJPEG:
		return raw(raceHex(t, raceJPEGSOF))
	case CodecAAC:
		payload := make([]byte, 100)
		hdr, err := DumpAACConfig(raceAACConfig, len(payload))
		if err != nil {
			t.Fatal(err)
		}
		return []Frame{{Codec: codec, DTS: dts, PTS: dts, Data: append(hdr, payload...), Prefix: len(hdr)}}
	}
	return raw(make([]byte, 160))
}

// readTrack 读取轨道对外提供的全部信息，模拟 Hook、getMediaInfo、getMediaList 等读取方；
// 返回读到的字节总数，只为让每次读取的结果都被用上。
func readTrack(tr Track) int {
	n := int(tr.Info().Frames)
	if tr.Ready() {
		n++
	}
	if v, ok := tr.(interface{ ExtraData() []byte }); ok {
		n += len(v.ExtraData())
	}
	if v, ok := tr.(interface{ FrameRate() float64 }); ok {
		n += int(v.FrameRate())
	}
	switch v := tr.(type) {
	case *H264Track:
		n += len(v.SPS()) + len(v.PPS()) + len(v.ConfigFrames())
	case *H265Track:
		n += len(v.VPS()) + len(v.SPS()) + len(v.PPS()) + len(v.ConfigFrames())
	case *AACTrack:
		n += len(v.Config())
	}
	return n
}

// raceCase 是一种要做并发读写的轨道，newTrack 每次返回一条全新的轨道。
type raceCase struct {
	name     string
	codec    CodecID
	newTrack func() Track
}

// raceCases 创建每种有统计或参数的轨道：H.264、H.265、AAC、G.711、Opus、VP8、VP9、AV1、MP2V、MP3、MP2A、JPEG。
func raceCases(t *testing.T) []raceCase {
	return []raceCase{
		{"H264", CodecH264, func() Track { return NewH264Track(nil, nil, nil) }},
		{"H265", CodecH265, func() Track { return NewH265Track(nil, nil, nil, nil) }},
		{"AAC", CodecAAC, func() Track {
			tr, err := NewAACTrack(nil, nil)
			if err != nil {
				t.Error(err)
			}
			return tr
		}},
		{"G711", CodecG711A, func() Track {
			tr, err := NewG711Track(CodecG711A, nil)
			if err != nil {
				t.Error(err)
			}
			return tr
		}},
		{"Opus", CodecOpus, func() Track { return NewOpusTrack(nil) }},
		{"VP8", CodecVP8, func() Track { return NewVPxTrack(CodecVP8, 0, nil) }},
		{"VP9", CodecVP9, func() Track { return NewVPxTrack(CodecVP9, 0, nil) }},
		{"AV1", CodecAV1, func() Track { return NewAV1Track(0, nil) }},
		{"MP2V", CodecMP2V, func() Track { return NewMP2VTrack(nil) }},
		{"MP3", CodecMP3, func() Track { return NewMP3Track(0, 0, nil) }},
		{"MP2A", CodecMP2A, func() Track {
			return &rtpAudioTrack{audioTrack: audioTrack{trackBase: newTrackBase(CodecMP2A, nil), sampleBit: audioSampleBit}}
		}},
		{"JPEG", CodecJPEG, func() Track { return &jpegTrack{videoTrack: videoTrack{trackBase: newTrackBase(CodecJPEG, nil)}} }},
	}
}

// raceSetExtra 模拟 RTMP 序列头到达：对有 SetExtraData 的编码在写入轮里重复设置配置，和收包、查询并发。
func raceSetExtra(t *testing.T, codec CodecID, tr Track) {
	s, ok := tr.(interface{ SetExtraData([]byte) })
	if !ok {
		return
	}
	switch codec {
	case CodecAV1:
		s.SetExtraData(raceHex(t, raceAV1Config))
	case CodecAAC:
		s.SetExtraData(raceAACConfig)
	}
}

// raceOnce 在一条轨道上并发读写：读取协程循环取信息，当前协程写入若干轮帧。
func raceOnce(t *testing.T, c raceCase) {
	tr := c.newTrack()
	var done atomic.Bool
	var wg sync.WaitGroup
	wg.Go(func() {
		for !done.Load() {
			readTrack(tr)
		}
	})
	for round := range raceRounds {
		for _, f := range raceFrames(t, c.codec, round) {
			if _, err := tr.Input(f); err != nil {
				t.Error(err)
			}
		}
		raceSetExtra(t, c.codec, tr)
	}
	done.Store(true)
	wg.Wait()
	info := tr.Info()
	if info.Frames == 0 {
		t.Errorf("%s 写入结束后帧数应大于 0", c.name)
	}
	// 写入的样本必须真的走到「学习参数」的分支，否则用例测不到参数字段的竞争。
	if slices.Contains(raceParamCodecs, c.codec) && (!tr.Ready() || info.Width == 0 || info.Height == 0) {
		t.Errorf("%s 没有学到视频参数 %+v", c.name, info)
	}
	if c.codec == CodecMP3 || c.codec == CodecMP2A || c.codec == CodecAAC {
		if !tr.Ready() || info.SampleRate == 0 || info.Channels == 0 {
			t.Errorf("%s 没有学到音频参数 %+v", c.name, info)
		}
	}
}

// TestTrackConcurrentInputAndRead 覆盖：收包协程写入轨道时，读取协程同时取轨道信息，不能有数据竞争。
// 官方版的轨道统计在同一个线程里更新，Go 版的收包和查询在不同协程，所以轨道自己要保证读写互斥；
// 需要用 -race 运行才能发现问题。
func TestTrackConcurrentInputAndRead(t *testing.T) {
	t.Parallel()
	for _, c := range raceCases(t) {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			for range raceTracks {
				raceOnce(t, c)
			}
		})
	}
}
