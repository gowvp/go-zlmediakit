package media

import (
	"bytes"
	"testing"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// TestCodecTrack 直接用真实裸帧验证工厂、关键帧、配置和状态，防止只透传 RTMP 包也能过关。
// 允许超长：同一条视频轨道先收无效帧再收正常帧，连续检查就绪状态和关键帧增量，才能看出无效帧对后续计数的影响。
func TestCodecTrack(t *testing.T) {
	for name, id := range map[string]CodecID{"av01": CodecAV1, "vp08": CodecVP8, "vp09": CodecVP9, "mp3": CodecMP3} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tr, err := NewFactory().NewTrack(id, TrackParams{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range [][]byte{nil, {0}, {0x0a, 0xff, 0x7f}} {
				if _, err := tr.Input(Frame{Codec: id, Data: p}); err != nil {
					t.Fatal(err)
				}
			}
			if id == CodecMP3 {
				checkMP3Sample(t, tr)
				return
			}
			if tr.Ready() {
				t.Fatal("无效帧不能使视频就绪")
			}
			// AV1 的越界长度包仍以序列头起始，官方按首字节记为关键帧。
			previous := tr.Info().KeyFrames
			if id == CodecAV1 && previous != 1 {
				t.Fatalf("越界 OBU 计数 %d", previous)
			}
			key, inter := w.VPxSample(name)
			if id == CodecAV1 {
				if (Frame{Codec: id, Data: key}).IsKey() {
					t.Fatal("首个 OBU 为分隔符时不标关键帧")
				}
				key = key[2:]
			}
			for i, data := range [][]byte{key, inter, key} {
				frames, err := tr.Input(Frame{Codec: id, Data: data, DTS: uint64(i * 40)})
				if err != nil || len(frames) != 1 || !bytes.Equal(frames[0].Data, data) || frames[0].IsKey() != (i != 1) {
					t.Fatalf("帧 %d 不符，%+v %v", i, frames, err)
				}
			}
			info := tr.Info()
			if !tr.Ready() || info.Width != 64 || info.Height != 48 || info.KeyFrames != previous+2 {
				t.Fatalf("视频轨道 %+v", info)
			}
		})
	}
}

// checkMP3Sample 用无协商参数的轨道检查从帧头补齐音频参数的路径。
func checkMP3Sample(t *testing.T, tr Track) {
	t.Helper()
	data := w.MP3Sample()
	frames, err := tr.Input(Frame{Codec: CodecMP3, Data: data})
	info := tr.Info()
	if err != nil || len(frames) != 1 || !bytes.Equal(frames[0].Data, data) || !tr.Ready() || info.Channels != 1 || info.SampleRate != 44100 || info.SampleBit != 16 {
		t.Fatalf("MP3 轨道 %+v，错误 %v", info, err)
	}
}

// TestVPxRecord 检查配置读取、截断保护和副本隔离，防止下游修改配置污染后续播放。
func TestVPxRecord(t *testing.T) {
	for _, id := range []CodecID{CodecVP8, CodecVP9} {
		tr := NewVPxTrack(id, 25, nil)
		config := []byte{0, 31, 128, 2, 2, 2, 0, 0}
		tr.SetExtraData(config)
		tr.SetExtraData(config[:7])
		tr.SetExtraData([]byte{0, 0, 0, 0, 0, 0, 1, 0})
		tr.ExtraData()[0] = 1
		if tr.Ready() || !bytes.Equal(config, tr.ExtraData()) {
			t.Fatalf("配置回读 %x", tr.ExtraData())
		}
	}
}
