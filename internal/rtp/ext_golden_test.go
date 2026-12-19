package rtp

import (
	"bytes"
	"context"
	"encoding/json"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

type extDecodeCase struct {
	name, file string
	codec      media.CodecID
	clock      uint32
	from, to   int
	decode     func(*Packet) []media.Frame
}

// extDecoders 标明每个样片第一帧的字节范围，直接与解出的帧比较，不经过 Go 打包器。
func extDecoders() []extDecodeCase {
	return []extDecodeCase{
		{"opus", "libopus.audio", media.CodecOpus, 48000, 176, 763, NewOpusDecoder().Input},
		{"l16", "pcm_s16be.audio", media.CodecL16, 48000, 0, 960, NewL16Decoder().Input},
		{"mp2", "mp2.audio", media.CodecMP2A, 90000, 0, 384, NewMP2ADecoder().Input},
		{"mp3", "libmp3lame.audio", media.CodecMP3, 48000, 0, 384, NewMP3Decoder().Input},
		{"vp8", "libvpx.ivf", media.CodecVP8, 90000, 44, 0, NewVP8Decoder().Input},
		{"vp9", "libvpx-vp9.ivf", media.CodecVP9, 90000, 44, 0, NewVP9Decoder().Input},
		{"av1", "libaom-av1.ivf", media.CodecAV1, 90000, 46, 0, NewAV1Decoder().Input},
		{"jpeg", "jpeg.jpg", media.CodecJPEG, 90000, 0, 0, NewJPEGDecoder().Input},
	}
}

// TestRTPExtConcurrent 并发地把官方 RTSP 包直接交给不同解包器，检查帧数、顺序、时间和内容。
func TestRTPExtConcurrent(t *testing.T) {
	for _, c := range extDecoders() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			packets := c.packets(t)
			data, err := os.ReadFile(filepath.Join("../../testdata/media", "ext-"+c.file))
			if err != nil {
				t.Fatal(err)
			}
			if c.to == 0 {
				c.to = len(data)
			}
			want := data[c.from:c.to]
			var frames []media.Frame
			for _, p := range packets {
				frames = append(frames, c.decode(p)...)
			}
			c.verify(t, frames, want)
			t.Run("ffprobe", func(t *testing.T) { c.probe(t, frames, data) })
		})
	}
}

// packets 复用金样的相对时间和序号，把每个 RTP 头补全后喂给解包器。
func (c extDecodeCase) packets(t *testing.T) []*Packet {
	raw, err := os.ReadFile(filepath.Join(goldenDir, "ext_"+c.name+"_normal.json"))
	if err != nil {
		t.Fatal(err)
	}
	var g struct{ Packets []goldenPacket }
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	var capture goldenCapture
	capture.Tracks = append(capture.Tracks, struct {
		Codec   string         `json:"codec"`
		FirstTS uint32         `json:"first_ts"`
		Packets []goldenPacket `json:"packets"`
	}{Packets: g.Packets})
	return goldenToPackets(t, capture, c.clock)
}

// verify 通用音频在下个时间戳才出上一帧，MP3 每包直接出帧，其他编码每组出一帧。
func (c extDecodeCase) verify(t *testing.T, frames []media.Frame, want []byte) {
	count := 5
	if c.name == "opus" || c.name == "l16" {
		count--
	}
	if c.name == "mp3" {
		count *= 3
	}
	if len(frames) != count {
		t.Fatalf("解出 %d 帧，期望 %d 帧", len(frames), count)
	}
	for i, f := range frames {
		stamp := uint64(i * 40)
		body := want
		if c.name == "mp3" {
			stamp = 0
			start := 184 * (i % 3)
			body = want[start:min(start+184, len(want))]
		}
		if f.Codec != c.codec || framePTS(f) != stamp {
			t.Fatalf("第 %d 帧编码 %d，时间戳 %d，期望 %d、%d", i, f.Codec, framePTS(f), c.codec, stamp)
		}
		if c.name == "jpeg" {
			extCompareJPEG(t, f.Payload(), want)
			continue
		}
		if !bytes.Equal(f.Payload(), body) {
			t.Fatalf("第 %d 帧与原始素材不符，长度 %d / %d", i, len(f.Payload()), len(body))
		}
	}
}

// extCompareJPEG 比较扫描结果而非 JFIF 元数据，重建的 DRI、量化表和霍夫曼表必须能正确解码。
func extCompareJPEG(t *testing.T, got, want []byte) {
	a, err := jpeg.Decode(bytes.NewReader(got))
	if err != nil {
		t.Fatal(err)
	}
	b, err := jpeg.Decode(bytes.NewReader(want))
	if err != nil {
		t.Fatal(err)
	}
	if a.Bounds() != b.Bounds() {
		t.Fatal("JPEG 宽高不一致")
	}
	for y := range a.Bounds().Dy() {
		for x := range a.Bounds().Dx() {
			if a.At(x, y) != b.At(x, y) {
				t.Fatalf("JPEG 像素 (%d,%d) 不一致", x, y)
			}
		}
	}
}

// probe 比较官方包解出的首帧和原素材的 ffprobe 轨道信息，容器头和未测试的后续帧保留原样。
func (c extDecodeCase) probe(t *testing.T, frames []media.Frame, source []byte) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("媒体轨道检查需要本机 ffprobe")
	}
	decoded := frames[0].Payload()
	if c.name == "mp3" {
		// MP3 每个片段独立交付，装回 MPEG 码流时按序拼回第一个音频帧。
		decoded = bytes.Join([][]byte{decoded, frames[1].Data, frames[2].Data}, nil)
	}
	rebuilt := append(bytes.Clone(source[:c.from]), decoded...)
	rebuilt = append(rebuilt, source[c.to:]...)
	inspect := func(data []byte) []byte {
		args := []string{"-v", "error", "-show_entries", "stream=codec_name,width,height,sample_rate,channels", "-of", "json"}
		if c.name == "l16" {
			args = append(args, "-f", "s16be", "-sample_rate", "48000", "-ch_layout", "stereo")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "ffprobe", append(args, "pipe:0")...)
		cmd.Stdin = bytes.NewReader(data)
		out, err := cmd.CombinedOutput()
		if err != nil || !bytes.Contains(out, []byte("codec_name")) {
			t.Fatalf("ffprobe 无有效输出 %v %s", err, out)
		}
		return out
	}
	if want, got := inspect(source), inspect(rebuilt); !bytes.Equal(want, got) {
		t.Fatalf("原素材 %s 解包后 %s", want, got)
	}
}
