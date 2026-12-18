package media

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// mediaDir 是 testdata/media 的相对路径（测试的工作目录是包目录）。
const mediaDir = "../../testdata/media"

// readMaterial 读取 testdata/media 下的一个素材文件。
func readMaterial(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(mediaDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// annexBFrames 把 Annex-B 码流拆成一个 NAL 一帧，DTS 每帧加 step 毫秒。
func annexBFrames(t *testing.T, data []byte, codec CodecID, step uint64) []Frame {
	t.Helper()
	prefix := startCodeLen(data)
	if prefix == 0 {
		t.Fatal("素材不是 Annex-B 码流")
	}
	var frames []Frame
	splitAnnexB(data, prefix, func(sub []byte, p int) {
		frames = append(frames, Frame{Codec: codec, DTS: uint64(len(frames)) * step, Data: sub, Prefix: p})
	})
	return frames
}

// feed 把帧依次输入轨道，收集所有转发出来的帧。
func feed(t *testing.T, tr Track, frames []Frame) []Frame {
	t.Helper()
	var out []Frame
	for _, f := range frames {
		got, err := tr.Input(f)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, got...)
	}
	return out
}

// mustInput 输入一帧，出错直接让测试失败，返回转发出来的帧。
func mustInput(t *testing.T, tr Track, f Frame) []Frame {
	t.Helper()
	out, err := tr.Input(f)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// mustAAC 创建 AAC 轨道，出错直接让测试失败。
func mustAAC(t *testing.T, cfg []byte) *AACTrack {
	t.Helper()
	tr, err := NewAACTrack(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

// mustDump 生成 ADTS 头，出错直接让测试失败。
func mustDump(t *testing.T, cfg []byte, payloadLen int) []byte {
	t.Helper()
	h, err := DumpAACConfig(cfg, payloadLen)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// nal 构造一个带 4 字节起始码的帧，header 是 NAL 头（后面的字节随意）。
func nal(codec CodecID, dts uint64, header ...byte) Frame {
	data := append([]byte{0, 0, 0, 1}, header...)
	return Frame{Codec: codec, DTS: dts, Data: data, Prefix: 4}
}

// TestH264TrackFromRealStream 用 x264 生成的 320x240、15fps 码流（SPS/PPS 在流里）：
// 输入后轨道就绪，宽高帧率来自 SPS，配置帧和 SEI 都被转发，统计里不计配置帧和 SEI。
func TestH264TrackFromRealStream(t *testing.T) {
	frames := annexBFrames(t, readMaterial(t, "h264_320x240_15.h264"), CodecH264, 66)
	tr := NewH264Track(nil, nil, nil)
	if tr.Ready() {
		t.Fatal("空轨道不应就绪")
	}
	out := feed(t, tr, frames)
	info := tr.Info()
	if !info.Ready || info.Width != 320 || info.Height != 240 || info.FPS != 15 {
		t.Fatalf("Info = %+v", info)
	}
	if info.CodecID != CodecH264 || info.CodecName != "H264" || info.CodecType != TrackVideo {
		t.Fatalf("编码字段 = %+v", info)
	}
	if info.KeyFrames != 1 || info.GopSize != 1 {
		t.Fatalf("关键帧 %d，GOP %d", info.KeyFrames, info.GopSize)
	}
	counted := uint64(0)
	for _, f := range frames {
		if !f.IsConfig() && !f.IsDroppable() {
			counted++
		}
	}
	if info.Frames != counted || counted == 0 {
		t.Fatalf("Frames = %d，期望 %d", info.Frames, counted)
	}
	if len(out) != len(frames) {
		t.Fatalf("转发 %d 帧，输入 %d 帧（没有 AUD，不应丢帧）", len(out), len(frames))
	}
}

// TestH264TrackInsertsConfigBeforeKeyFrame 关键帧前面没有紧挨着 SPS、PPS 时，补发 SPS、PPS；
// 已经紧挨着时不重复补发。
// 允许超长：一个场景里要连续观察三次输入的输出，拆开会丢掉前后状态的关联。
func TestH264TrackInsertsConfigBeforeKeyFrame(t *testing.T) {
	data := readMaterial(t, "h264_320x240_15.h264")
	var sps, pps []byte
	for _, f := range annexBFrames(t, data, CodecH264, 1) {
		switch f.nalType() {
		case h264NALSPS:
			sps = f.Payload()
		case h264NALPPS:
			pps = f.Payload()
		}
	}
	tr := NewH264Track(sps, pps, nil)
	if !tr.Ready() || tr.Info().Width != 320 {
		t.Fatalf("带参数集创建应立即就绪: %+v", tr.Info())
	}
	idr := nal(CodecH264, 100, 0x65, 0x88, 0x84)
	out, err := tr.Input(idr)
	if err != nil || len(out) != 3 {
		t.Fatalf("第一个 IDR：转发 %d 帧 err=%v，期望补发 SPS、PPS 后跟 IDR", len(out), err)
	}
	if out[0].nalType() != h264NALSPS || out[1].nalType() != h264NALPPS || out[2].nalType() != h264NALIDR {
		t.Fatalf("顺序不对: %d %d %d", out[0].nalType(), out[1].nalType(), out[2].nalType())
	}
	if out[0].DTS != 100 || !bytes.Equal(out[0].Payload(), sps) || out[0].Prefix != 4 {
		t.Fatalf("补发的 SPS = %+v", out[0])
	}
	if _, err := tr.Input(nal(CodecH264, 140, 0x41, 0x9a)); err != nil {
		t.Fatal(err)
	}
	out = mustInput(t, tr, nal(CodecH264, 200, 0x65, 0x88, 0x84))
	if len(out) != 3 {
		t.Fatalf("第二个 IDR 应再次补发配置，转发 %d 帧", len(out))
	}
	// 自带 SPS、PPS 的关键帧不再补发。
	feedAll := []Frame{nal(CodecH264, 300, 0x67, 0x42), nal(CodecH264, 300, 0x68, 0xce), nal(CodecH264, 300, 0x65, 0x88, 0x84)}
	got := feed(t, tr, feedAll)
	if len(got) != 3 {
		t.Fatalf("自带配置的关键帧转发 %d 帧，期望 3", len(got))
	}
	if tr.Info().KeyFrames != 3 {
		t.Fatalf("关键帧数 = %d，期望 3（补发的配置帧不计数）", tr.Info().KeyFrames)
	}
}

// TestH264TrackSplitsAggregatedFrame 未就绪时，SPS、PPS、IDR 连在一个帧里要拆开处理，AUD 丢弃。
func TestH264TrackSplitsAggregatedFrame(t *testing.T) {
	data := readMaterial(t, "h264_320x240_15.h264")
	tr := NewH264Track(nil, nil, nil)
	aud := []byte{0, 0, 0, 1, 0x09, 0xf0}
	whole := append(aud, data...)
	out, err := tr.Input(Frame{Codec: CodecH264, DTS: 5, Data: whole, Prefix: 4})
	if err != nil {
		t.Fatal(err)
	}
	if !tr.Ready() || tr.Info().Width != 320 {
		t.Fatalf("拆开后应就绪: %+v", tr.Info())
	}
	for _, f := range out {
		if f.nalType() == h264NALAUD {
			t.Fatal("AUD 应当被丢弃")
		}
		if f.DTS != 5 {
			t.Fatalf("拆出的子帧 DTS = %d，应继承 5", f.DTS)
		}
	}
}

// TestH264TrackBadParameterSets 参数集无效或为空时不 panic，宽高保持 0，就绪与否只看参数集是否非空。
func TestH264TrackBadParameterSets(t *testing.T) {
	tr := NewH264Track([]byte{0x67, 0xff}, []byte{0x68}, nil)
	if !tr.Ready() || tr.Info().Width != 0 {
		t.Fatalf("Info = %+v", tr.Info())
	}
	if _, err := tr.Input(nal(CodecH264, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Input(Frame{}); err != nil {
		t.Fatal(err)
	}
	if cf := NewH264Track(nil, nil, nil).ConfigFrames(); cf != nil {
		t.Fatal("未就绪的轨道不应有配置帧")
	}
}

// TestH264TrackConfigFrames 就绪后 ConfigFrames 返回 SPS、PPS 两帧，带 4 字节起始码。
func TestH264TrackConfigFrames(t *testing.T) {
	tr := NewH264Track([]byte{0x67, 1, 2, 3}, []byte{0x68, 4}, nil)
	cf := tr.ConfigFrames()
	if len(cf) != 2 || !bytes.Equal(cf[0].Data, []byte{0, 0, 0, 1, 0x67, 1, 2, 3}) || !bytes.Equal(cf[1].Data, []byte{0, 0, 0, 1, 0x68, 4}) {
		t.Fatalf("配置帧 = %+v", cf)
	}
	if !bytes.Equal(tr.SPS(), []byte{0x67, 1, 2, 3}) || !bytes.Equal(tr.PPS(), []byte{0x68, 4}) {
		t.Fatal("SPS、PPS 读取不对")
	}
}

// TestH265TrackFromRealStream x265 生成的 640x360、25fps 码流（参数集在流里重复出现）。
func TestH265TrackFromRealStream(t *testing.T) {
	frames := annexBFrames(t, readMaterial(t, "h265_640x360_25.h265"), CodecH265, 40)
	tr := NewH265Track(nil, nil, nil, nil)
	feed(t, tr, frames)
	info := tr.Info()
	if !info.Ready || info.Width != 640 || info.Height != 360 || info.FPS != 25 {
		t.Fatalf("Info = %+v", info)
	}
	if info.CodecID != CodecH265 || info.CodecName != "H265" || info.KeyFrames < 1 {
		t.Fatalf("Info = %+v", info)
	}
	if len(tr.VPS()) == 0 || len(tr.SPS()) == 0 || len(tr.PPS()) == 0 || len(tr.ConfigFrames()) != 3 {
		t.Fatal("参数集没有缓存下来")
	}
}

// TestH265TrackInsertsConfig 关键帧（IDR_W_RADL，类型 19）前补发 VPS、SPS、PPS，紧挨着配置时不补。
func TestH265TrackInsertsConfig(t *testing.T) {
	tr := NewH265Track([]byte{0x40, 1, 1}, []byte{0x42, 1, 1}, []byte{0x44, 1, 1}, nil)
	idr := nal(CodecH265, 10, 19<<1, 0x01, 0x80)
	out, err := tr.Input(idr)
	if err != nil || len(out) != 4 {
		t.Fatalf("转发 %d 帧 err=%v，期望 VPS、SPS、PPS、IDR", len(out), err)
	}
	if out[0].nalType() != h265NALVPS || out[1].nalType() != h265NALSPS || out[2].nalType() != h265NALPPS {
		t.Fatal("补发顺序不对")
	}
	out = mustInput(t, tr, nal(CodecH265, 20, 1<<1, 0x01, 0x80))
	if len(out) != 1 {
		t.Fatalf("普通帧转发 %d 帧", len(out))
	}
	// 前缀 SEI 在已就绪时也走拆分路径，不会补发配置，也不计入帧数。
	before := tr.Info().Frames
	if out = mustInput(t, tr, nal(CodecH265, 30, h265NALSEIPrefix<<1, 1)); len(out) != 1 || tr.Info().Frames != before {
		t.Fatalf("SEI 处理不对: %d 帧, Frames %d→%d", len(out), before, tr.Info().Frames)
	}
}

// TestFrameClassification 关键帧、配置帧、可丢弃帧的判定，含「起始位没置位的 IDR 不算关键帧」这个怪癖。
func TestFrameClassification(t *testing.T) {
	cases := []struct {
		name              string
		f                 Frame
		key, config, drop bool
	}{
		{"h264 IDR", nal(CodecH264, 0, 0x65, 0x88), true, false, false},
		{"h264 IDR 非首片", nal(CodecH264, 0, 0x65, 0x08), false, false, false},
		{"h264 P", nal(CodecH264, 0, 0x41, 0x9a), false, false, false},
		{"h264 SPS", nal(CodecH264, 0, 0x67, 0x42), false, true, false},
		{"h264 PPS", nal(CodecH264, 0, 0x68, 0xce), false, true, false},
		{"h264 SEI", nal(CodecH264, 0, 0x06, 0x05), false, false, true},
		{"h264 AUD", nal(CodecH264, 0, 0x09, 0xf0), false, false, true},
		{"h264 空帧", Frame{Codec: CodecH264}, false, false, false},
		{"h265 IDR_W_RADL", nal(CodecH265, 0, 19<<1, 1, 0x80), true, false, false},
		{"h265 CRA", nal(CodecH265, 0, 21<<1, 1, 0x80), true, false, false},
		{"h265 BLA", nal(CodecH265, 0, 16<<1, 1, 0x80), true, false, false},
		{"h265 IDR 非首片", nal(CodecH265, 0, 19<<1, 1, 0x00), false, false, false},
		{"h265 TRAIL", nal(CodecH265, 0, 1<<1, 1, 0x80), false, false, false},
		{"h265 VPS", nal(CodecH265, 0, 32<<1, 1), false, true, false},
		{"h265 SPS", nal(CodecH265, 0, 33<<1, 1), false, true, false},
		{"h265 PPS", nal(CodecH265, 0, 34<<1, 1), false, true, false},
		{"h265 AUD", nal(CodecH265, 0, 35<<1, 1), false, false, true},
		{"h265 SEI 前缀", nal(CodecH265, 0, 39<<1, 1), false, false, true},
		{"h265 SEI 后缀", nal(CodecH265, 0, 40<<1, 1), false, false, true},
		{"aac", Frame{Codec: CodecAAC, Data: []byte{1, 2, 3}}, false, false, false},
	}
	for _, c := range cases {
		if c.f.IsKey() != c.key || c.f.IsConfig() != c.config || c.f.IsDroppable() != c.drop {
			t.Errorf("%s: key=%v config=%v drop=%v，期望 %v %v %v", c.name,
				c.f.IsKey(), c.f.IsConfig(), c.f.IsDroppable(), c.key, c.config, c.drop)
		}
	}
	if (Frame{Data: []byte{1}, Prefix: 5}).Payload() != nil {
		t.Error("前缀超出数据长度时 Payload 应为 nil")
	}
}

// TestSplitAnnexB 起始码 3、4 字节混合、结尾 3 字节内的起始码不拆（官方 memfind 的搜索范围）。
func TestSplitAnnexB(t *testing.T) {
	data := []byte{0, 0, 0, 1, 0x67, 1, 0, 0, 1, 0x68, 2, 3, 0, 0, 0, 1, 0x65, 9}
	var subs [][]byte
	var prefixes []int
	splitAnnexB(data, 4, func(sub []byte, p int) {
		subs = append(subs, sub)
		prefixes = append(prefixes, p)
	})
	if len(subs) != 3 || prefixes[0] != 4 || prefixes[1] != 3 || prefixes[2] != 4 {
		t.Fatalf("拆分结果 %x 前缀 %v", subs, prefixes)
	}
	if !bytes.Equal(subs[1], []byte{0, 0, 1, 0x68, 2, 3}) || !bytes.Equal(subs[2], []byte{0, 0, 0, 1, 0x65, 9}) {
		t.Fatalf("子帧内容不对: %x", subs)
	}
	// 数据尾部紧跟起始码、后面不足 3 字节：官方找不到，整段当一帧。
	tail := []byte{0, 0, 0, 1, 0x67, 1, 0, 0, 1}
	n := 0
	splitAnnexB(tail, 4, func([]byte, int) { n++ })
	if n != 1 {
		t.Fatalf("尾部起始码应被忽略，得到 %d 帧", n)
	}
	splitAnnexB([]byte{1, 2}, 9, func([]byte, int) { t.Fatal("前缀超长不应回调") })
}

// TestAACTrackFromADTSFile 一整个 ADTS 文件作为一帧输入：拆成单帧、时间戳按 1024 采样递增、参数来自头。
func TestAACTrackFromADTSFile(t *testing.T) {
	for _, c := range []struct {
		file string
		rate int
		step uint64
	}{{"aac_44100.aac", 44100, 23}, {"aac_48000.aac", 48000, 21}, {"aac_8000.aac", 8000, 128}} {
		data := readMaterial(t, c.file)
		tr, err := NewAACTrack(nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if tr.Ready() {
			t.Fatal("空轨道不应就绪")
		}
		out, err := tr.Input(Frame{DTS: 1000, Data: data, Prefix: ADTSHeaderLen})
		if err != nil {
			t.Fatal(err)
		}
		info := tr.Info()
		if !info.Ready || info.SampleRate != c.rate || info.Channels != 1 || info.SampleBit != 16 {
			t.Fatalf("%s: Info = %+v", c.file, info)
		}
		if info.CodecID != CodecAAC || info.CodecName != "mpeg4-generic" || info.CodecType != TrackAudio {
			t.Fatalf("%s: 编码字段 = %+v", c.file, info)
		}
		if len(out) < 5 || uint64(len(out)) != info.Frames {
			t.Fatalf("%s: 转发 %d 帧，Frames=%d", c.file, len(out), info.Frames)
		}
		if out[0].DTS != 1000 || out[1].DTS != 1000+c.step || out[2].DTS != 1000+2*c.step {
			t.Fatalf("%s: DTS = %d %d %d", c.file, out[0].DTS, out[1].DTS, out[2].DTS)
		}
		if len(tr.Config()) != 2 {
			t.Fatalf("配置 = %x", tr.Config())
		}
	}
}

// TestAACTrackRawFrame 有配置时，裸帧会被补上 ADTS 头，头里的长度、采样率、声道与配置一致。
func TestAACTrackRawFrame(t *testing.T) {
	tr, err := NewAACTrack([]byte{0x12, 0x10}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if info := tr.Info(); info.SampleRate != 44100 || info.Channels != 2 {
		t.Fatalf("Info = %+v", info)
	}
	out, err := tr.Input(Frame{DTS: 7, PTS: 9, Data: []byte{1, 2, 3, 4, 5}})
	if err != nil || len(out) != 1 {
		t.Fatalf("out=%d err=%v", len(out), err)
	}
	f := out[0]
	if f.Prefix != ADTSHeaderLen || AACFrameLength(f.Data) != 12 || f.DTS != 7 || f.PTS != 0 {
		t.Fatalf("帧 = %+v", f)
	}
	if !bytes.Equal(f.Payload(), []byte{1, 2, 3, 4, 5}) {
		t.Fatalf("负载 = %x", f.Payload())
	}
	// 只有头、没有负载的帧不转发。
	hdr := mustDump(t, []byte{0x12, 0x10}, 0)
	if out := mustInput(t, tr, Frame{Data: hdr, Prefix: len(hdr)}); len(out) != 0 {
		t.Fatal("没有负载的帧不应转发")
	}
}

// TestAACTrackErrors 配置太短、没有配置的裸帧、断言失败的配置、采样率为 0 的多帧包都返回错误而不是 panic。
func TestAACTrackErrors(t *testing.T) {
	if _, err := NewAACTrack([]byte{0x12}, nil); !errors.Is(err, ErrAACConfigTooShort) {
		t.Fatalf("err = %v", err)
	}
	if _, err := NewAACTrack([]byte{0x00, 0x10}, nil); !errors.Is(err, ErrAACAssert) {
		t.Fatalf("profile 0 应触发断言: %v", err)
	}
	empty := mustAAC(t, nil)
	if _, err := empty.Input(Frame{Data: []byte{1, 2, 3}}); !errors.Is(err, ErrAACNotReady) {
		t.Fatalf("err = %v", err)
	}
	// 配置无法解析（扩展头不完整）：轨道就绪但采样率为 0，多帧包无法推算时间戳。
	bad, err := NewAACTrack([]byte{0x12, 0x00, 0x05, 0x08}, nil)
	if err != nil || !bad.Ready() || bad.Info().SampleRate != 0 {
		t.Fatalf("bad = %+v err=%v", bad, err)
	}
	h1 := mustDump(t, []byte{0x12, 0x10}, 3)
	two := append(append(append([]byte{}, h1...), 1, 2, 3), append(append([]byte{}, h1...), 4, 5, 6)...)
	if _, err := bad.Input(Frame{Data: two, Prefix: ADTSHeaderLen}); !errors.Is(err, ErrAACZeroSampleRate) {
		t.Fatalf("err = %v", err)
	}
	// 帧长超出数据：不处理这一帧。
	long := append(append([]byte{}, h1...), 1)
	tr := mustAAC(t, []byte{0x12, 0x10})
	if out, err := tr.Input(Frame{Data: long, Prefix: ADTSHeaderLen}); err != nil || len(out) != 0 {
		t.Fatalf("长度不符的帧 out=%d err=%v", len(out), err)
	}
}

// TestFixedAudioTracks G.711 固定 8000/1/16，Opus 固定 48000/2/16，都立即就绪，直接转发并计数。
func TestFixedAudioTracks(t *testing.T) {
	for _, codec := range []CodecID{CodecG711A, CodecG711U} {
		tr, err := NewG711Track(codec, nil)
		if err != nil {
			t.Fatal(err)
		}
		out := mustInput(t, tr, Frame{DTS: 20, Data: make([]byte, 160)})
		info := tr.Info()
		if len(out) != 1 || !info.Ready || info.SampleRate != 8000 || info.Channels != 1 || info.SampleBit != 16 ||
			info.Frames != 1 || info.CodecID != codec || info.CodecType != TrackAudio {
			t.Fatalf("G711 Info = %+v", info)
		}
	}
	if _, err := NewG711Track(CodecAAC, nil); err == nil {
		t.Fatal("G711 轨道不接受 AAC")
	}
	op := NewOpusTrack(nil)
	if out := mustInput(t, op, Frame{Data: []byte{1}}); len(out) != 1 {
		t.Fatal("Opus 应转发")
	}
	if info := op.Info(); !info.Ready || info.SampleRate != 48000 || info.Channels != 2 || info.SampleBit != 16 || info.CodecName != "opus" {
		t.Fatalf("Opus Info = %+v", info)
	}
}

// TestVideoInfoFPSFromGop 视频帧率不可用时，getMediaList 的 fps 用 GOP 大小和间隔反推。
func TestVideoInfoFPSFromGop(t *testing.T) {
	now := time.Unix(100, 0)
	tr := NewH264Track([]byte{0x67, 0xff}, []byte{0x68}, func() time.Time { return now })
	idr := func(dts uint64) Frame { return nal(CodecH264, dts, 0x65, 0x88) }
	p := func(dts uint64) Frame { return nal(CodecH264, dts, 0x41, 0x9a) }
	for i, f := range []Frame{idr(0), p(40), p(80), p(120), p(160), p(200), p(240), p(280), p(320), p(360)} {
		if _, err := tr.Input(f); err != nil {
			t.Fatal(i, err)
		}
	}
	now = now.Add(time.Second)
	if _, err := tr.Input(idr(400)); err != nil {
		t.Fatal(err)
	}
	info := tr.Info()
	if info.GopSize != 10 || info.GopIntervalMs != 1000 || info.FPS != 10 {
		t.Fatalf("Info = %+v", info)
	}
}

// TestVideoTrackReadyNeedsAllParameterSets 缺任何一个参数集都不就绪：H264 要 SPS 和 PPS，H265 要 VPS、SPS、PPS。
func TestVideoTrackReadyNeedsAllParameterSets(t *testing.T) {
	sps, pps, vps := []byte{0x67, 1}, []byte{0x68, 2}, []byte{0x40, 3}
	h264 := []*H264Track{NewH264Track(sps, nil, nil), NewH264Track(nil, pps, nil), NewH264Track(nil, nil, nil)}
	for i, tr := range h264 {
		if tr.Ready() || tr.Info().Ready {
			t.Errorf("H264 缺参数集的轨道 %d 不应就绪", i)
		}
	}
	h265 := []*H265Track{
		NewH265Track(vps, sps, nil, nil), NewH265Track(vps, nil, pps, nil), NewH265Track(nil, sps, pps, nil), NewH265Track(nil, nil, nil, nil),
	}
	for i, tr := range h265 {
		if tr.Ready() || tr.Info().Ready {
			t.Errorf("H265 缺参数集的轨道 %d 不应就绪", i)
		}
	}
	if !NewH265Track(vps, sps, pps, nil).Ready() || !NewH264Track(sps, pps, nil).Ready() {
		t.Error("参数集齐全应就绪")
	}
}
