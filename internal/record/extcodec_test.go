package record

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
)

// mp2vSampleFPS 是样片计入序列扩展后的播放帧率，ffprobe 的包间隔是 1/15 秒。
const mp2vSampleFPS = 15

// extraStartMS 模拟 RTP 从非零时刻起步，和 MP2A 推流用的 90000 个时钟刻度一致。
const extraStartMS = 1000

// ivfSample 是 IVF 样片解析出的宽高和帧列表。
type ivfSample struct {
	width, height int
	frames        []media.Frame
}

// loadIVFForRecord 读取 IVF 样片并按文件头时基换算毫秒；AV1 去掉 RTP 层不会带的时间分隔 OBU，
// 让首帧按官方 AV1Frame 的规则识别为关键帧。
func loadIVFForRecord(t *testing.T, name string, codec media.CodecID, stripTemporal bool) ivfSample {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(mediaDir, name))
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 32 || string(data[:4]) != "DKIF" {
		t.Fatalf("%s 不是 IVF 文件", name)
	}
	rate := uint64(binary.LittleEndian.Uint32(data[16:20]))
	scale := uint64(binary.LittleEndian.Uint32(data[20:24]))
	if rate == 0 || scale == 0 {
		t.Fatalf("%s 的 IVF 时基非法", name)
	}
	s := ivfSample{
		width:  int(binary.LittleEndian.Uint16(data[12:14])),
		height: int(binary.LittleEndian.Uint16(data[14:16])),
	}
	for off := 32; off+12 <= len(data); {
		size := int(binary.LittleEndian.Uint32(data[off : off+4]))
		ts := binary.LittleEndian.Uint64(data[off+4 : off+12])
		off += 12
		if off+size > len(data) {
			t.Fatalf("%s 帧长度越界", name)
		}
		payload := data[off : off+size]
		off += size
		if stripTemporal {
			payload = stripAV1TemporalDelimiter(payload)
		}
		s.frames = append(s.frames, media.Frame{Codec: codec, DTS: ts * scale * 1000 / rate, Data: payload})
	}
	return s
}

// stripAV1TemporalDelimiter 去掉 AV1 帧开头的时间分隔 OBU（类型 2），和 RTP 封装里省略它的做法一致。
func stripAV1TemporalDelimiter(data []byte) []byte {
	for len(data) >= 2 && (data[0]>>3)&0x0f == 2 {
		hdr := 1
		if data[0]&0x04 != 0 {
			hdr++
		}
		total := hdr
		if data[0]&0x02 != 0 && hdr < len(data) {
			size := 0
			shift := 0
			i := hdr
			for i < len(data) && shift < 56 {
				b := data[i]
				i++
				shift += 7
				size |= int(b&0x7f) << (shift - 7)
				if b&0x80 == 0 {
					break
				}
			}
			total = i + size
		} else {
			total = len(data)
		}
		if total <= hdr || total > len(data) {
			return data
		}
		data = data[total:]
	}
	return data
}

// loadMP2VFramesForRecord 线性扫描起始码，把两幅图像间的序列头和 GOP 头放到后一帧，避免解码器丢掉新参数。
func loadMP2VFramesForRecord(t *testing.T) []media.Frame {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(mediaDir, "mp2v_320x240_15.m2v"))
	if err != nil {
		t.Fatal(err)
	}
	var frames []media.Frame
	start, picture := 0, false
	for i := 0; i+3 < len(data); i++ {
		if data[i] != 0 || data[i+1] != 0 || data[i+2] != 1 {
			continue
		}
		code := data[i+3]
		if code != 0 && code != 0xb3 && code != 0xb8 {
			continue
		}
		if picture {
			frames = append(frames, media.Frame{Codec: media.CodecMP2V, DTS: uint64(len(frames)) * 1000 / mp2vSampleFPS, Data: data[start:i]})
			start = i
		}
		picture = code == 0
	}
	if !picture {
		t.Fatal("MPEG-2 样片没有完整的末帧")
	}
	return append(frames, media.Frame{Codec: media.CodecMP2V, DTS: uint64(len(frames)) * 1000 / mp2vSampleFPS, Data: data[start:]})
}

// loadMP2AFramesForRecord 逐帧读头，把补齐字节算在当前帧内，避免后面的包失去同步。
func loadMP2AFramesForRecord(t *testing.T) []media.Frame {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(mediaDir, "mp2a_44100_stereo.mp2"))
	if err != nil {
		t.Fatal(err)
	}
	var frames []media.Frame
	for off := 0; off < len(data); {
		h, ok := media.ParseMPEGAudioFrame(data[off:])
		if !ok || h.FrameSize <= 0 || h.FrameSize > len(data)-off {
			t.Fatalf("MP2A 样片在偏移 %d 处帧头错误或数据不完整", off)
		}
		dts := uint64(len(frames) * h.SamplesPerFrame * 1000 / h.SampleRate)
		frames = append(frames, media.Frame{Codec: media.CodecMP2A, DTS: dts, Data: data[off : off+h.FrameSize]})
		off += h.FrameSize
	}
	return frames
}

// loadJPEGFramesForRecord 用实际 RTP 编解包重建 JPEG 头，使样本大小和官方接收 RTSP 后一致。
// 写入层单次建轨需要三帧学习参数，再喂四帧对应官方录制的四个样本。
func loadJPEGFramesForRecord(t *testing.T) []media.Frame {
	t.Helper()
	jpeg, err := os.ReadFile(filepath.Join(mediaDir, "jpeg_320x240.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	maker, err := rtp.NewMaker(rtp.MakerConfig{PayloadType: 26, MTU: 1400, SampleRate: 90000})
	if err != nil {
		t.Fatal(err)
	}
	enc, dec := rtp.NewJPEGEncoder(maker), rtp.NewJPEGDecoder()
	var frames []media.Frame
	for i := range 7 {
		for _, pkt := range enc.Input(media.Frame{Codec: media.CodecJPEG, DTS: uint64(i) * 40, Data: jpeg}) {
			frames = append(frames, dec.Input(pkt)...)
		}
	}
	return frames
}

// extraCodecCase 描述一个新增编码的测试输入。
type extraCodecCase struct {
	name       string
	codec      media.CodecID
	track      media.Track
	frames     []media.Frame
	wantFrames int
}

// newExtraCodecTrack 走和线上相同的工厂，MP2A 先用 SDP 的 RTP 时钟再从帧头校正采样率。
func newExtraCodecTrack(t *testing.T, codec media.CodecID) media.Track {
	t.Helper()
	tr, err := media.NewFactory().NewTrack(codec, media.TrackParams{SampleRate: 90000, Channels: 2}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

// extraCodecCases 返回六种能从真实样片生成的最小录制用例。
func extraCodecCases(t *testing.T) []extraCodecCase {
	t.Helper()
	vp8 := loadIVFForRecord(t, "vp8_320x240_15.ivf", media.CodecVP8, false)
	vp9 := loadIVFForRecord(t, "vp9_320x240_15.ivf", media.CodecVP9, false)
	av1 := loadIVFForRecord(t, "av1_320x240_10.ivf", media.CodecAV1, true)
	return []extraCodecCase{
		{name: "vp8", codec: media.CodecVP8, track: newExtraCodecTrack(t, media.CodecVP8), frames: vp8.frames, wantFrames: 15},
		{name: "vp9", codec: media.CodecVP9, track: newExtraCodecTrack(t, media.CodecVP9), frames: vp9.frames, wantFrames: 15},
		{name: "av1", codec: media.CodecAV1, track: newExtraCodecTrack(t, media.CodecAV1), frames: av1.frames, wantFrames: 10},
		{name: "jpeg", codec: media.CodecJPEG, track: newExtraCodecTrack(t, media.CodecJPEG), frames: loadJPEGFramesForRecord(t), wantFrames: 4},
		{name: "mp2v", codec: media.CodecMP2V, track: newExtraCodecTrack(t, media.CodecMP2V), frames: loadMP2VFramesForRecord(t), wantFrames: 15},
		{name: "mp2a", codec: media.CodecMP2A, track: newExtraCodecTrack(t, media.CodecMP2A), frames: loadMP2AFramesForRecord(t), wantFrames: 39},
	}
}

// feedExtraTrack 用 media.Sink 按官方录制流程喂帧：轨道就绪并加进封装器后，缓存帧补发，
// 封装器输出的帧通过 OnFrame 写进 muxer。
func feedExtraTrack(t *testing.T, tr media.Track, frames []media.Frame, m *MP4Muxer, startMS uint64) {
	t.Helper()
	up := media.NewStamp()
	sink := media.NewSink(media.SinkConfig{
		WaitTrackReady: 10 * time.Second, WaitAddTrack: 3 * time.Second, WaitAudioData: time.Second,
		UnreadyFrameCache: 100, EnableAudio: true,
	}, media.SinkHandler{
		OnAllTrackReady: func(tracks []media.Track) {
			for _, x := range tracks {
				if err := m.AddTrack(x); err != nil {
					t.Errorf("加轨道: %v", err)
				}
			}
		},
		OnFrame: func(f media.Frame) {
			// MP4 金样经过服务端的相对时间戳修正。fMP4 只测试文件写入器，直接给它源时钟。
			if m.frag == nil {
				dts, pts := up.Revise(int64(f.DTS), int64(f.PTS), false)
				f.DTS, f.PTS = uint64(dts), uint64(pts)
			}
			if _, err := m.InputFrame(f); err != nil {
				t.Errorf("写帧: %v", err)
			}
		},
	}, nil)
	sink.SetMuteAudio(false)
	if err := sink.SetMaxTrackCount(1); err != nil {
		t.Fatal(err)
	}
	if !sink.AddTrack(tr) {
		t.Fatal("加轨道被拒绝")
	}
	for _, f := range frames {
		f.DTS += startMS
		f.PTS = f.DTS
		if _, err := sink.InputFrame(f); err != nil {
			t.Fatal(err)
		}
	}
}

// writeExtraMP4 把用例写成 MP4 文件，返回路径。
func writeExtraMP4(t *testing.T, c extraCodecCase, fastStart bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), c.name+".mp4")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() // 尽力清理：测试里的临时文件
	m, err := NewMP4Muxer(f, fastStart)
	if err != nil {
		t.Fatal(err)
	}
	feedExtraTrack(t, c.track, c.frames, m, extraStartMS)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	keepForDebug(t, path)
	return path
}

// writeExtraFMP4 把用例写成 fMP4 文件，返回路径。
func writeExtraFMP4(t *testing.T, c extraCodecCase) string {
	t.Helper()
	var out bytes.Buffer
	m := NewFMP4Muxer(&out, false)
	feedExtraTrack(t, c.track, c.frames, m, extraStartMS)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), c.name+"_fmp4.mp4")
	if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	keepForDebug(t, path)
	return path
}

// TestMP4Muxer_extraCodecs 用官方 RTSP 录制摘要逐项检查真实写入结果，防止只和写入器自身的配置比较。
func TestMP4Muxer_extraCodecs(t *testing.T) {
	for _, c := range extraCodecCases(t) {
		t.Run(c.name, func(t *testing.T) {
			path := writeExtraMP4(t, c, false)
			checkExtraDecode(t, path)
			raw, err := os.ReadFile(filepath.Join(mp4GoldenDir+"_ext", c.name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var want probe.FileSummary
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), probeTimeout)
			defer cancel()
			got, err := probe.Summarize(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.FileType, want.FileType) || !slices.Equal(got.Boxes, want.Boxes) {
				t.Errorf("文件类型或盒子路径不同：%v %v，期望 %v %v", got.FileType, got.Boxes, want.FileType, want.Boxes)
			}
			if len(got.Configs) != 1 || !slices.Equal(got.Configs, want.Configs) {
				t.Errorf("配置盒子不同：%v，期望 %v", got.Configs, want.Configs)
			}
			checkExtraSamples(t, got, &want)
		})
	}
}

// checkExtraSamples 核对轨道和逐包信息。官方 RTP 按微秒累计后截断到毫秒，
// 样片直写按文件时基换算，两次取整会相差 1 毫秒。MP2A 已对齐整毫秒，要求完全一致。
func checkExtraSamples(t *testing.T, got, want *probe.FileSummary) {
	t.Helper()
	if len(got.Streams) != 1 || len(want.Streams) != 1 {
		t.Fatalf("轨道数为 %d，金样为 %d", len(got.Streams), len(want.Streams))
	}
	g, w := got.Streams[0], want.Streams[0]
	var tolerance int64 = 1
	if g.Type == "audio" {
		tolerance = 0
	}
	if delta := got.DurationMs - want.DurationMs; delta < -tolerance || delta > tolerance {
		t.Errorf("时长 %d，期望 %d", got.DurationMs, want.DurationMs)
	}
	if g != w {
		t.Errorf("轨道参数不同：%+v，期望 %+v", g, w)
	}
	if len(got.Packets) != len(want.Packets) {
		t.Fatalf("包数 %d，期望 %d", len(got.Packets), len(want.Packets))
	}
	for i, p := range got.Packets {
		q := want.Packets[i]
		if p.Stream != q.Stream || p.Size != q.Size || p.Key != q.Key || p.HasDTS != q.HasDTS || p.HasPTS != q.HasPTS {
			t.Fatalf("第 %d 个包不同：%+v，期望 %+v", i, p, q)
		}
		for _, delta := range []int64{p.PTSMs - q.PTSMs, p.DTSMs - q.DTSMs, p.DurationMs - q.DurationMs} {
			if delta < -tolerance || delta > tolerance {
				t.Fatalf("第 %d 个包时间不同：%+v，期望 %+v", i, p, q)
			}
		}
	}
}

// checkExtraDecode 同时检查退出码和错误输出，因为 ffmpeg 遇到部分坏帧仍然会正常退出。
func checkExtraDecode(t *testing.T, path string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), probeTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-i", path, "-f", "null", "-").CombinedOutput()
	if err != nil || len(out) != 0 {
		t.Errorf("ffmpeg 解码异常：%v，%s", err, out)
	}
}

// TestFMP4Muxer_extraCodecs fMP4 文件模式写出的六种编码：顶层盒子结构完整，ffprobe 流参数和帧数与 MP4 一致，
// 初始化段里的配置盒子路径和内容和 MP4 相同。
// 允许超长：遍历六种新增编码并比对 fMP4 与 MP4 的流参数、帧数与初始化段。
func TestFMP4Muxer_extraCodecs(t *testing.T) {
	for _, c := range extraCodecCases(t) {
		t.Run(c.name, func(t *testing.T) {
			// 两个封装器各用一条新轨道，避免上一条已经就绪的轨道多转发就绪前的帧。
			mp4Case, fmp4Case := c, c
			mp4Case.track = newExtraCodecTrack(t, c.codec)
			fmp4Case.track = newExtraCodecTrack(t, c.codec)
			mp4 := writeExtraMP4(t, mp4Case, false)
			fmp4 := writeExtraFMP4(t, fmp4Case)
			checkExtraDecode(t, fmp4)
			got := probeFile(t, fmp4)
			want := probeFile(t, mp4)
			if len(got.Streams) != 1 || len(want.Streams) != 1 {
				t.Fatalf("轨道数不对: fmp4=%d mp4=%d", len(got.Streams), len(want.Streams))
			}
			g, w := got.Streams[0], want.Streams[0]
			if g.Codec != w.Codec || g.Width != w.Width || g.Height != w.Height || g.SampleRate != w.SampleRate || g.Channels != w.Channels {
				t.Errorf("流参数不同: fmp4=%+v mp4=%+v", g, w)
			}
			if len(got.Packets) != c.wantFrames || len(want.Packets) != c.wantFrames {
				t.Errorf("帧数不同: fmp4=%d mp4=%d 期望 %d", len(got.Packets), len(want.Packets), c.wantFrames)
			}
			data, err := os.ReadFile(fmp4)
			if err != nil {
				t.Fatal(err)
			}
			types := topLevelTypes(t, data)
			if len(types) < 4 || types[0] != "ftyp" || types[len(types)-1] != "mfra" {
				t.Errorf("fMP4 顶层盒子不对: %v", types)
			}
			gc, err := probe.ReadConfigBoxes(fmp4)
			if err != nil {
				t.Fatal(err)
			}
			wc, err := probe.ReadConfigBoxes(mp4)
			if err != nil {
				t.Fatal(err)
			}
			if len(gc) != 1 || len(wc) != 1 || gc[0] != wc[0] {
				t.Errorf("配置盒子不同: fmp4=%+v mp4=%+v", gc, wc)
			}
		})
	}
}

// TestMP4Muxer_extraCodecNoMerger 新视频编码不走 H.264、H.265 的 NAL 合并器，同一时刻两帧会分别写成两个样本；
// MP2A 作为音频轨道也不带合并器。
// 允许超长：遍历验证各新增编码不走 NAL 合并器且独立写入两个样本。
func TestMP4Muxer_extraCodecNoMerger(t *testing.T) {
	for _, c := range extraCodecCases(t) {
		t.Run(c.name, func(t *testing.T) {
			f, err := os.Create(filepath.Join(t.TempDir(), "x.mp4"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close() // 尽力清理：测试里的临时文件
			m, err := NewMP4Muxer(f, false)
			if err != nil {
				t.Fatal(err)
			}
			if !c.track.Ready() {
				if err := m.AddTrack(c.track); err == nil {
					t.Fatal("未就绪轨道应加不进去")
				}
			}
			// 喂到轨道就绪后加入封装器，检查 merger 字段。
			for _, fr := range c.frames {
				_, err := c.track.Input(fr)
				if err != nil {
					t.Fatal(err)
				}

				if c.track.Ready() {
					break
				}
			}

			if c.track.Ready() {
				if err := m.AddTrack(c.track); err != nil {
					t.Fatal(err)
				}
				if got := m.tracks[0].merger; got != nil {
					t.Errorf("编码 %s 不应有 merger", c.codec.Name())
				}
			}
		})
	}
}

// TestMP4Writer_H266SampleEntry H266 只有写入器支持：vvc1 样本描述里写 vvcC 盒子，内容原样复制 extra，
// 不依赖 ffprobe 是否认 VVC。
func TestMP4Writer_H266SampleEntry(t *testing.T) {
	extra := []byte{0x01, 0x02, 0x03, 0x04, 0xde, 0xad}
	path := filepath.Join(t.TempDir(), "h266.mp4")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() // 尽力清理：测试里的临时文件
	w, err := NewMP4Writer(f, false)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := w.AddTrack(TrackConfig{Codec: media.CodecH266, Width: 640, Height: 360, Extra: extra})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.WriteSample(idx, []byte{1, 2, 3}, 0, 0, true); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	cfgs, err := probe.ReadConfigBoxes(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfgs) != 1 || cfgs[0].Path != "moov/trak/mdia/minf/stbl/stsd/vvc1/vvcC" || cfgs[0].Hex != hex.EncodeToString(extra) {
		t.Errorf("vvcC 盒子不对: %+v", cfgs)
	}
}

// TestMP4Writer_MP2AObjectRate MP2A 采样率高于 24000 时 esds 写 MPEG-1 音频对象 0x6B，否则写 MPEG-2 音频对象 0x69；
// 样本描述四字符码始终是 mp4a。
// 允许超长：遍历验证不同采样率下 MP2A 对象的 esds 描述符生成。
func TestMP4Writer_MP2AObjectRate(t *testing.T) {
	for _, c := range []struct {
		rate int
		want byte
	}{{44100, 0x6b}, {24000, 0x69}, {22050, 0x69}, {0, 0x69}} {
		path := filepath.Join(t.TempDir(), "mp2a.mp4")
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		w, err := NewMP4Writer(f, false)
		if err != nil {
			t.Fatal(err)
		}
		idx, err := w.AddTrack(TrackConfig{Codec: media.CodecMP2A, Channels: 2, SampleRate: c.rate, SampleBits: 32})
		if err != nil {
			t.Fatal(err)
		}
		if err := w.WriteSample(idx, []byte{1, 2, 3, 4}, 0, 0, false); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		f.Close() // 尽力清理：测试里的临时文件
		cfgs, err := probe.ReadConfigBoxes(path)
		if err != nil {
			t.Fatal(err)
		}
		if len(cfgs) != 1 || cfgs[0].Path != "moov/trak/mdia/minf/stbl/stsd/mp4a/esds" {
			t.Fatalf("rate=%d esds 路径不对: %+v", c.rate, cfgs)
		}
		raw, err := hex.DecodeString(cfgs[0].Hex)
		if err != nil {
			t.Fatal(err)
		}
		// esds 载荷：版本标志(4) + ES 描述符(5+3) + 解码器配置描述符头(5) 后第一个字节是 objectTypeIndication。
		const objOffset = 4 + 5 + 3 + 5
		if len(raw) <= objOffset || raw[objOffset] != c.want {
			t.Errorf("rate=%d object = %#x，期望 %#x（esds=% x）", c.rate, raw[min(objOffset, len(raw)-1)], c.want, raw)
		}
	}
}

// TestMP4Write_extraCodecsConcurrent 多个协程同时写不同编码的 MP4，验证录制路径没有共享可变状态（配合 -race）。
func TestMP4Write_extraCodecsConcurrent(t *testing.T) {
	cases := extraCodecCases(t)
	var wg sync.WaitGroup
	for _, c := range cases {
		for range 2 {
			tr := newExtraCodecTrack(t, c.codec)
			wg.Add(1)
			go func() {
				defer wg.Done()
				// 每个协程用独立轨道实例和文件，只共享只读的帧切片。
				cc := c
				cc.track = tr
				path := writeExtraMP4(t, cc, false)
				ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
				defer cancel()
				if _, err := probe.Run(ctx, path, probe.Options{}); err != nil {
					t.Errorf("%s 并发录制后 ffprobe 失败: %v", c.name, err)
				}
			}()
		}
	}
	wg.Wait()
}

// TestFMP4Muxer_zeroDTS 从零开始直写同一段 MP2V，确认首两个样本都能按源时钟展示。
func TestFMP4Muxer_zeroDTS(t *testing.T) {
	frames := loadMP2VFramesForRecord(t)
	var out bytes.Buffer
	m := NewFMP4Muxer(&out, false)
	feedExtraTrack(t, newExtraCodecTrack(t, media.CodecMP2V), frames, m, 0)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mp2v-zero.mp4")
	if err := os.WriteFile(path, out.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	got := probeFile(t, path)
	if len(got.Packets) != len(frames) {
		t.Fatalf("MP2V 样本数 %d，预期 %d", len(got.Packets), len(frames))
	}
	// O(n) 逐帧核对，防止解码器按同一时间戳丢掉首帧。
	for i, p := range got.Packets {
		t.Logf("第 %d 帧源 DTS=%d，成片 DTS=%d PTS=%d，关键帧=%t", i, frames[i].DTS, p.DTSMs, p.PTSMs, p.Key)
		if !p.HasDTS || !p.HasPTS || p.DTSMs != int64(frames[i].DTS) || p.PTSMs != p.DTSMs || p.Key != frames[i].IsKey() {
			t.Errorf("MP2V 时间或关键帧不符，包 %+v", p)
		}
	}
	checkExtraDecode(t, path)
}
