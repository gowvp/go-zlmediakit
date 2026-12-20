package record

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestCodecInfoFor 能写进 MP4 的编码返回对应的对象类型和四字符码，不能写的编码返回 ErrUnsupportedCodec。
// 允许超长：集中表驱动验证全量音视频编码对象类型、四字符码与错误返回。
func TestCodecInfoFor(t *testing.T) {
	video := []struct {
		codec  media.CodecID
		tag    string
		object byte
	}{
		{media.CodecH264, "avc1", objectH264},
		{media.CodecH265, "hvc1", objectH265},
		{media.CodecH266, "vvc1", objectH266},
		{media.CodecVP8, "vp08", objectVP8},
		{media.CodecVP9, "vp09", objectVP9},
		{media.CodecAV1, "av01", objectAV1},
		{media.CodecJPEG, "mp4v", objectJPEG},
		{media.CodecMP2V, "mp4v", objectMP2V},
	}
	for _, c := range video {
		info, err := codecInfoFor(c.codec, 44100)
		if err != nil || info.tag != c.tag || info.object != c.object || !info.video {
			t.Errorf("%s: got %+v %v, want tag %s object %#x video", c.codec.Name(), info, err, c.tag, c.object)
		}
	}
	audio := []struct {
		codec  media.CodecID
		tag    string
		object byte
	}{
		{media.CodecAAC, "mp4a", objectAAC},
		{media.CodecG711A, "alaw", objectG711A},
		{media.CodecG711U, "ulaw", objectG711U},
		{media.CodecOpus, "Opus", objectOpus},
		{media.CodecMP3, "mp4a", objectMP1A},
		{media.CodecMP2A, "mp4a", objectMP1A},
	}
	for _, c := range audio {
		info, err := codecInfoFor(c.codec, 44100)
		if err != nil || info.tag != c.tag || info.object != c.object || info.video {
			t.Errorf("%s: got %+v %v, want tag %s object %#x audio", c.codec.Name(), info, err, c.tag, c.object)
		}
	}
	lo, errLo := codecInfoFor(media.CodecMP3, 22050)
	hi, errHi := codecInfoFor(media.CodecMP3, 44100)
	mplo, errMPLo := codecInfoFor(media.CodecMP2A, 24000)
	mphi, errMPHi := codecInfoFor(media.CodecMP2A, 24001)
	if errLo != nil || errHi != nil || errMPLo != nil || errMPHi != nil {
		t.Fatal(errLo, errHi, errMPLo, errMPHi)
	}
	if lo.object != objectMP3 || hi.object != objectMP1A || mplo.object != objectMP3 || mphi.object != objectMP1A {
		t.Errorf("MP3/MP2A 对象类型不对: %+v %+v %+v %+v", lo, hi, mplo, mphi)
	}
	for _, codec := range []media.CodecID{media.CodecL16, media.CodecTS, media.CodecPS, media.CodecADPCM, media.CodecInvalid} {
		if _, err := codecInfoFor(codec, 0); !errors.Is(err, ErrUnsupportedCodec) {
			t.Errorf("%s 应当返回 ErrUnsupportedCodec, got %v", codec.Name(), err)
		}
	}
}

// TestAVCConfig 过短的参数集报错；基线档位没有扩展字段，高档位多 4 个字节。
func TestAVCConfig(t *testing.T) {
	for _, c := range []struct{ sps, pps []byte }{{nil, []byte{1}}, {[]byte{0x67, 0x42, 0}, []byte{1}}, {[]byte{0x67, 0x42, 0, 0x1f}, nil}} {
		if _, err := media.AVCConfig(c.sps, c.pps); !errors.Is(err, media.ErrBadParameterSet) {
			t.Errorf("sps=%v pps=%v: got %v", c.sps, c.pps, err)
		}
	}
	base, err := media.AVCConfig([]byte{0x67, 0x42, 0xc0, 0x1f, 0xaa}, []byte{0x68, 0xce})
	if err != nil {
		t.Fatal(err)
	}
	if want := 6 + 2 + 5 + 1 + 2 + 2; len(base) != want {
		t.Errorf("基线档位长度 %d, want %d", len(base), want)
	}
	if base[0] != 1 || base[1] != 0x42 || base[4] != 0xFF || base[5] != 0xE1 {
		t.Errorf("头部字段不对: % x", base[:6])
	}
}

// TestAVCConfig_highProfile 高档位的 avcC 末尾固定是 FC F8 F8 00：官方 libflv 写扩展字段时用的 chroma_format_idc、
// bit_depth_luma_minus8、bit_depth_chroma_minus8 没有人从 SPS 里解析赋值，恒为 0（官方版录出的 MP4 里是 fc f8 f8 00，
// 即便样片是 High 档位 4:2:0，按 SPS 写应当是 fd f8 f8 00）。
func TestAVCConfig_highProfile(t *testing.T) {
	src := loadFLVSource(t, filepath.Join(mediaDir, "h264_aac.mp4"))
	var tr *media.H264Track
	for _, x := range src.tracks {
		if h, ok := x.(*media.H264Track); ok {
			tr = h
		}
	}
	out, err := media.AVCConfig(tr.SPS(), tr.PPS())
	if err != nil {
		t.Fatal(err)
	}
	n := len(out)
	if out[1] != 100 || !bytes.Equal(out[n-4:], []byte{0xFC, 0xF8, 0xF8, 0}) {
		t.Errorf("High 档位扩展字段不对: profile=%d tail=% x", out[1], out[n-4:])
	}
}

// TestAVCConfig_extensionProfiles 官方 libflv 认的 12 个 profile_idc 都带 4 字节扩展，其余档位（基线、Main、Extended 等）不带；
// 扩展字节与 SPS 里实际的色度格式、位深无关（SPS 里的 chroma_format_idc 故意写成 1）。
func TestAVCConfig_extensionProfiles(t *testing.T) {
	pps := []byte{0x68, 0xce}
	for _, profile := range []byte{100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134} {
		out, err := media.AVCConfig([]byte{0x67, profile, 0, 0x1f, 0xa0, 0, 0}, pps)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasSuffix(out, []byte{0xFC, 0xF8, 0xF8, 0}) || len(out) != 6+2+7+1+2+2+4 {
			t.Errorf("profile %d: 应当带 4 字节扩展: % x", profile, out)
		}
	}
	for _, profile := range []byte{66, 77, 88, 99, 101, 255} {
		out, err := media.AVCConfig([]byte{0x67, profile, 0, 0x1f, 0xff}, pps)
		if err != nil {
			t.Fatal(err)
		}
		if len(out) != 6+2+5+1+2+2 {
			t.Errorf("profile %d: 不应带扩展: % x", profile, out)
		}
	}
}

// TestHEVCConfig 过短或缺失的参数集报错；样片能生成包含 VPS、SPS、PPS 三个数组的 hvcC。
func TestHEVCConfig(t *testing.T) {
	if _, err := media.HEVCConfig(nil, nil, nil); !errors.Is(err, media.ErrBadParameterSet) {
		t.Errorf("空参数集应当报错, got %v", err)
	}
	if _, err := media.HEVCConfig([]byte{0x40, 1, 2}, []byte{0x42, 1, 2}, []byte{0x44, 1}); !errors.Is(err, media.ErrBadParameterSet) {
		t.Errorf("过短的参数集应当报错, got %v", err)
	}
	src := loadFLVSource(t, filepath.Join(mediaDir, "h265_aac.mp4"))
	for _, x := range src.tracks {
		tr, ok := x.(*media.H265Track)
		if !ok {
			continue
		}
		out, err := media.HEVCConfig(tr.VPS(), tr.SPS(), tr.PPS())
		if err != nil {
			t.Fatal(err)
		}
		const arraysAt = 22 // hvcC 固定头 22 字节，后面是数组个数
		if out[0] != 1 || out[arraysAt] != 3 {
			t.Errorf("hvcC 头不对: version=%d arrays=%d", out[0], out[arraysAt])
		}
	}
}

// TestTimeRuns 时间增量表：相邻 dts 之差分段合并；dts 不增长记 1；最后一个样本并进前一段。
func TestTimeRuns(t *testing.T) {
	s := []sample{{dts: 0}, {dts: 40}, {dts: 80}, {dts: 80}, {dts: 70}, {dts: 110}}
	got := timeRuns(s)
	// 0→40、40→80 合成一段 40；80→80、80→70 各记 1 合成一段；70→110 是 40，最后一个样本并入这一段
	want := []run{{2, 40}, {2, 1}, {2, 40}}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("第 %d 段: got %v want %v", i, got[i], want[i])
		}
	}
	if len(timeRuns(nil)) != 0 {
		t.Error("没有样本时应当没有分段")
	}
}

// TestCompositionRuns 合成时间偏移表：相同偏移合并；pts 小于 dts 时要求版本 1。
func TestCompositionRuns(t *testing.T) {
	runs, neg := compositionRuns([]sample{{dts: 0, pts: 80}, {dts: 40, pts: 120}, {dts: 80, pts: 80}})
	if neg || len(runs) != 2 || runs[0] != (run{2, 80}) || runs[1] != (run{1, 0}) {
		t.Errorf("正偏移: got %v %v", runs, neg)
	}
	if _, neg := compositionRuns([]sample{{dts: 40, pts: 0}}); !neg {
		t.Error("pts 小于 dts 应当标记为负偏移")
	}
}

// TestWriteStco_wide 块偏移加上后移量超过 4GB 时改写成 co64，否则是 stco。
func TestWriteStco_wide(t *testing.T) {
	tr := &mp4Track{samples: []sample{{offset: 100, size: 10}}}
	for _, c := range []struct {
		shift uint64
		typ   string
	}{{0, "stco"}, {1 << 32, "co64"}} {
		tr.shift = c.shift
		var b boxBuf
		writeStco(&b, tr, sampleChunks(tr.samples))
		if got := string(b.b[4:8]); got != c.typ {
			t.Errorf("shift=%d: got %s want %s", c.shift, got, c.typ)
		}
	}
}

// TestWriteEdts_delay 第一个样本的 pts 大于 0 时编辑列表有两条（先一段空编辑），否则一条。
func TestWriteEdts_delay(t *testing.T) {
	m := &movie{}
	for _, c := range []struct {
		pts     int64
		entries uint32
	}{{0, 1}, {100, 2}} {
		tr := &mp4Track{samples: []sample{{pts: c.pts, dts: 0}}, mdhdDuration: 1000}
		var b boxBuf
		m.writeEdts(&b, tr)
		// edts(8) + elst 头(8) + 版本标志(4) 之后是条目数
		if got := uint32(b.b[20])<<24 | uint32(b.b[21])<<16 | uint32(b.b[22])<<8 | uint32(b.b[23]); got != c.entries {
			t.Errorf("pts=%d: 条目数 got %d want %d", c.pts, got, c.entries)
		}
	}
}

// TestMP4Muxer_addTrackErrors 轨道没就绪、编码不支持都要报错，且不影响后面继续加轨道。
func TestMP4Muxer_addTrackErrors(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "x.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() // 尽力清理：测试里的临时文件
	m, err := NewMP4Muxer(f, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.AddTrack(media.NewH264Track(nil, nil, nil)); !errors.Is(err, ErrTrackNotReady) {
		t.Errorf("未就绪的轨道: got %v", err)
	}
	if err := m.InitSegment(); !errors.Is(err, ErrNotFMP4) {
		t.Errorf("MP4 封装器取初始化段: got %v", err)
	}
	if err := m.SaveSegment(); !errors.Is(err, ErrNotFMP4) {
		t.Errorf("MP4 封装器切分片: got %v", err)
	}
	g711, err := media.NewG711Track(media.CodecG711A, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.AddTrack(g711); err != nil {
		t.Fatal(err)
	}
	if m.HaveVideo() {
		t.Error("只有音频时 HaveVideo 应为假")
	}
	if ok, err := m.InputFrame(media.Frame{Codec: media.CodecH264, Data: []byte{1}}); ok || err != nil {
		t.Errorf("没有对应类型轨道的帧应当被丢弃: %v %v", ok, err)
	}
}

// failWriter 是第 n 次写入起一律失败的输出，用来测写错误的传播。
type failWriter struct{ left int }

// Write 在额度用完后返回错误。
func (w *failWriter) Write(p []byte) (int, error) {
	if w.left <= 0 {
		return 0, errors.New("磁盘满")
	}
	w.left--
	return len(p), nil
}

// audioCfg 是测试用的 G711A 轨道参数（不需要额外数据）。
var audioCfg = TrackConfig{Codec: media.CodecG711A, Channels: 1, SampleRate: 8000, SampleBits: 8}

// videoCfg 是测试用的 H264 轨道参数，avcC 内容随意（写入器原样放进样本描述）。
var videoCfg = TrackConfig{Codec: media.CodecH264, Width: 320, Height: 240, Extra: []byte{1, 0x42, 0, 0x1f, 0xff, 0xe1, 0, 0}}

// TestFMP4Writer_errors 轨道序号越界、编码不支持、写出失败后都返回错误，失败后写入器不再可用。
func TestFMP4Writer_errors(t *testing.T) {
	w := NewFMP4Writer(&bytes.Buffer{}, false)
	if _, err := w.AddTrack(TrackConfig{Codec: media.CodecL16}); !errors.Is(err, ErrUnsupportedCodec) {
		t.Errorf("L16: got %v", err)
	}
	idx, err := w.AddTrack(audioCfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []int{-1, 1} {
		if err := w.WriteSample(bad, []byte{1}, 0, 0, false); err == nil {
			t.Errorf("轨道 %d 不存在应当报错", bad)
		}
	}
	fw := NewFMP4Writer(&failWriter{}, true)
	idx, err = fw.AddTrack(audioCfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := fw.WriteSample(idx, []byte{1}, 0, 0, false); err != nil {
		t.Fatal(err)
	}
	if err := fw.SaveSegment(); err == nil {
		t.Fatal("输出失败应当返回错误")
	}
	if err := fw.WriteSample(idx, []byte{1}, 20, 20, false); err == nil {
		t.Error("失败后继续写应当返回错误")
	}
	if err := fw.InitSegment(); err == nil {
		t.Error("失败后取初始化段应当返回错误")
	}
}

// TestFMP4Writer_emptyAndIdempotent 没有样本时切分片什么也不输出；文件模式 Close 只写 mfra。
func TestFMP4Writer_emptyAndIdempotent(t *testing.T) {
	var out bytes.Buffer
	w := NewFMP4Writer(&out, false)
	if _, err := w.AddTrack(audioCfg); err != nil {
		t.Fatal(err)
	}
	if err := w.SaveSegment(); err != nil || out.Len() != 0 {
		t.Fatalf("空分片不应输出: %v, %d 字节", err, out.Len())
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if got := topLevelTypes(t, out.Bytes()); len(got) != 1 || got[0] != "mfra" {
		t.Errorf("只应有 mfra: %v", got)
	}
}

// TestFMP4Writer_wideTfdt 分片起点相对轨道第一个样本超过 31 位时，tfdt 改用版本 1。
func TestFMP4Writer_wideTfdt(t *testing.T) {
	var out bytes.Buffer
	w := NewFMP4Writer(&out, true)
	v, err := w.AddTrack(videoCfg)
	if err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		dts int64
		key bool
	}{{0, true}, {40, false}, {3_000_000_000, true}}
	for _, s := range steps {
		if err := w.WriteSample(v, []byte{1, 2, 3}, s.dts, s.dts, s.key); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	// 两个分片：第一个 tfdt 为 0（版本 0，16 字节），第二个起点 3e9 > INT32_MAX（版本 1，20 字节）
	data := out.Bytes()
	first := bytes.Index(data, []byte("tfdt"))
	second := bytes.Index(data[first+4:], []byte("tfdt")) + first + 4
	if data[first+4] != 0 || data[second+4] != 1 {
		t.Errorf("tfdt 版本不对: %d %d", data[first+4], data[second+4])
	}
}

// splitVideoFrames 从样片里取出 H264 轨道，以及“开头的配置帧和关键帧”“一个非关键帧”。
func splitVideoFrames(t *testing.T) (track media.Track, key []media.Frame, nonKey media.Frame) {
	t.Helper()
	src := loadFLVSource(t, filepath.Join(mediaDir, "h264_aac.mp4"))
	for _, x := range src.tracks {
		if x.Codec() == media.CodecH264 {
			track = x
		}
	}
	found := false
	for _, sf := range src.frames {
		f := sf.frame
		switch {
		case f.Codec != media.CodecH264:
		case f.IsKey() || f.IsConfig():
			key = append(key, f)
		case f.Decodable() && !found:
			nonKey, found = f, true
		}
	}
	if track == nil || !found {
		t.Fatal("样片里没有找到 H264 轨道或非关键帧")
	}
	return track, key, nonKey
}

// TestFMP4Muxer_forceSegmentAfterManyNonKey 连续 200 个以上非关键视频帧时强制切出一个分片，
// 即使一直没有新的关键帧。
func TestFMP4Muxer_forceSegmentAfterManyNonKey(t *testing.T) {
	track, key, nonKey := splitVideoFrames(t)
	var out bytes.Buffer
	m := NewFMP4Muxer(&out, true)
	if err := m.AddTrack(track); err != nil {
		t.Fatal(err)
	}
	for _, f := range key {
		f.DTS, f.PTS = 0, 0
		if _, err := m.InputFrame(f); err != nil {
			t.Fatal(err)
		}
	}
	for i := range maxNonKeyVideoRun + 5 {
		f := nonKey
		f.DTS = uint64(40 * (i + 1))
		f.PTS = f.DTS
		if _, err := m.InputFrame(f); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Count(out.String(), "moof"); got != 1 {
		t.Fatalf("超过 %d 个非关键帧后应当已输出 1 个分片, got %d", maxNonKeyVideoRun, got)
	}
}

// TestMP4Writer_badTrack 写入时轨道序号不存在要报错，编码不支持在加轨道时报错。
func TestMP4Writer_badTrack(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "x.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() // 尽力清理：测试里的临时文件
	w, err := NewMP4Writer(f, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.AddTrack(TrackConfig{Codec: media.CodecL16}); !errors.Is(err, ErrUnsupportedCodec) {
		t.Errorf("L16: got %v", err)
	}
	if err := w.WriteSample(0, []byte{1}, 0, 0, false); err == nil {
		t.Error("没有轨道时写样本应当报错")
	}
}

// TestMP4Writer_opus Opus 轨道写出 Opus 样本描述和 dOps，ffprobe 能读出编码、采样率和声道数。
func TestMP4Writer_opus(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opus.mp4")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() // 尽力清理：测试里的临时文件
	w, err := NewMP4Writer(f, true)
	if err != nil {
		t.Fatal(err)
	}
	head := append([]byte("OpusHead"), 1, 2, 0x38, 0x01, 0x80, 0xbb, 0, 0, 0, 0, 0)
	idx, err := w.AddTrack(TrackConfig{Codec: media.CodecOpus, Channels: 2, SampleRate: 48000, SampleBits: 32, Extra: head})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if err := w.WriteSample(idx, []byte{0xf8, 0xff, 0xfe}, int64(i*20), int64(i*20), true); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	m := probeFile(t, path)
	if len(m.Streams) != 1 || m.Streams[0].Codec != "opus" || m.Streams[0].SampleRate != 48000 || m.Streams[0].Channels != 2 {
		t.Errorf("Opus 轨道参数不对: %+v", m.Streams)
	}
}

// TestMP4Muxer_duration 封装器的 Duration 是各轨道相对时间戳的最大值（毫秒），从 0 起算。
func TestMP4Muxer_duration(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "d.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() // 尽力清理：测试里的临时文件
	m, err := NewMP4Muxer(f, false)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := media.NewG711Track(media.CodecG711A, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.AddTrack(tr); err != nil {
		t.Fatal(err)
	}
	for _, ts := range []uint64{5000, 5020, 5040, 5060} {
		if ok, err := m.InputFrame(media.Frame{Codec: media.CodecG711A, DTS: ts, Data: []byte{1, 2}}); !ok || err != nil {
			t.Fatalf("输入失败: %v %v", ok, err)
		}
	}
	if d := m.Duration(); d != 60 {
		t.Errorf("Duration=%d, want 60", d)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestMP4Indexed 没有加入封装器的轨道即使编码相同，也不能落到已登记的轨道里。
func TestMP4Indexed(t *testing.T) {
	mux := NewFMP4Muxer(&bytes.Buffer{}, true)
	tr, err := media.NewG711Track(media.CodecG711A, nil)
	if err != nil {
		t.Fatal(err)
	}
	tr.SetIndex(192)
	if err := mux.AddTrack(tr); err != nil {
		t.Fatal(err)
	}
	if ok, err := mux.InputFrame(media.Frame{Codec: media.CodecG711A, Index: 193, Data: []byte{1}}); ok || err != nil {
		t.Fatalf("未知轨道被写入 %v %v", ok, err)
	}
}
