package conformance

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
)

const (
	// 每秒一个完整视频片段，跨过默认 15 秒握手及保活时限。音频每 1008 毫秒发送七个 144 毫秒片段。
	variantRounds = 18
	// 默认 continue_push_ms 会为断开的发布端保留 15 秒，注销要等完整窗口。
	variantGrace = 15 * time.Second
	// 轮询上限 200 次，避免断流等待期间持续请求管理接口。
	variantPoll = 100 * time.Millisecond
	// IVF 文件头为 32 字节，其后的帧头按实收长度和帧号重建。
	variantIVFHeader = 32
)

type rtmpVariant struct {
	codec, file, want string
	frames            []probe.Packet
	period            time.Duration
}

// TestRTMPCodecVariants 用不同于 64×48 单声道金样的样片持续推拉，关闭直通，避免只验证原样转发。
func TestRTMPCodecVariants(t *testing.T) {
	harness.RequireFFmpeg(t)
	for _, v := range []rtmpVariant{
		{codec: "av01", file: "av1_320x240_10.ivf", want: "av1,320,240"},
		{codec: "vp08", file: "vp8_320x240_15.ivf", want: "vp8,320,240"},
		{codec: "vp09", file: "vp9_320x240_15.ivf", want: "vp9,320,240"},
		{codec: "mp3", file: "ext-libmp3lame.audio", want: "mp3,48000,2"},
	} {
		t.Run(v.codec, func(t *testing.T) {
			t.Parallel()
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "推拉独立 RTMP 变体流", Start: harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
				hlsOverlay("rtmp", "directProxy", "0"), hlsOverlay("protocol", "add_mute_audio", "0"), hlsOverlay("protocol", "modify_stamp", "0"),
			}}})
			v.frames = rtcProbePackets(t, v.file)
			v.period = time.Second
			if v.codec == "mp3" {
				v.frames = variantAudio(v.frames)
				v.period = 1008 * time.Millisecond
			}
			c.Doc("decode", func(srv harness.Server) (any, error) { return v.run(t, srv), nil })
		})
	}
}

// variantAudio 循环使用同一份六帧素材，每帧间隔取 1152 个 48 kHz 采样的时长。
func variantAudio(frames []probe.Packet) []probe.Packet {
	var out []probe.Packet
	for i := range 42 {
		p := frames[i%len(frames)]
		p.PTSMs = int64(i * 24)
		out = append(out, p)
	}
	return out
}

// variantOnline 轮询实际推流应用的登记状态，区分媒体注册与单纯握手成功。
func variantOnline(t *testing.T, srv harness.Server, stream string, want bool) {
	deadline := time.Now().Add(senderWait)
	if !want {
		deadline = deadline.Add(variantGrace)
	}
	for time.Now().Before(deadline) {
		if cameraOnline(t, srv, stream, "rtmp") == want {
			return
		}
		<-time.After(variantPoll)
	}
	t.Fatalf("RTMP %s 没有切换到在线状态 %t", stream, want)
}

// run 在正式计数前读完首个缓存片段，随后逐批验证所有消息，避免握手时间影响样本数。
func (v rtmpVariant) run(t *testing.T, srv harness.Server) string {
	stream := "variant-" + v.codec
	pub := rtmpPublisher(t, srv, stream)
	v.prime(t, pub)
	v.send(pub, 0)
	variantOnline(t, srv, stream, true)
	player, err := w.Dial(harness.ServerAddr(srv, srv.Ports().RTMP))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(player.Close)
	player.Setup()
	player.SendCmd(0, w.CreateStreamCmd(2))
	player.Drain("create")
	player.SendCmd(w.MediaStream, w.PlayCmd(4, stream))
	player.Drain("play", w.Quiet(rtmpQuiet))
	if !player.Saw("NetStream.Play.Start") || player.Err() != nil {
		t.Fatalf("播放失败 %v", player.Err())
	}
	data := v.header(t)
	tick := time.NewTicker(v.period)
	defer tick.Stop()
	for i := range variantRounds {
		<-tick.C
		v.send(pub, i+1)
		data = v.receive(t, player, i, data)
	}
	player.Close()
	pub.Close()
	variantOnline(t, srv, stream, false)
	return v.decode(t, data)
}

// header 沿用原文件的 IVF 容器时基，帧总数按照循环次数改写。MP3 不需要容器头。
func (v rtmpVariant) header(t *testing.T) []byte {
	if v.codec == "mp3" {
		return nil
	}
	file, err := os.ReadFile(filepath.Join(rtpCapMediaDir, v.file))
	if err != nil {
		t.Fatal(err)
	}
	data := file[:variantIVFHeader]
	binary.LittleEndian.PutUint32(data[24:], uint32(variantRounds*len(v.frames)))
	return data
}

// prime 显式声明单轨。AV1 的序列头来自样片首帧，避免硬套其他分辨率的配置。
func (v rtmpVariant) prime(t *testing.T, pub *w.Session) {
	meta := w.Obj(w.P("audiocodecid", w.Num(2)), w.P("stereo", w.Bool(true)), w.P("audiosamplerate", w.Num(48000)))
	if v.codec != "mp3" {
		id := binary.BigEndian.Uint32([]byte(v.codec))
		meta = w.Obj(w.P("videocodecid", w.Num(float64(id))), w.P("width", w.Num(320)), w.P("height", w.Num(240)))
	}
	pub.Send(w.Msg{Type: w.TypeData, Stream: w.MediaStream, Payload: w.SetDataFrame(meta)}, 4)
	if v.codec == "av01" {
		raw := v.frames[0].Data
		if len(raw) < 17 || !bytes.HasPrefix(raw, []byte{0x12, 0, 0x0a, 13}) {
			t.Fatal("样片首帧缺少 AV1 序列头")
		}
		config := append([]byte("\x90av01\x81\x20\x0c\x00"), raw[2:17]...)
		pub.Send(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Payload: config}, 7)
	}
}

// send 视频走 CodedFramesX，音频走传统立体声头，每批至多 42 帧。
func (v rtmpVariant) send(pub *w.Session, round int) {
	for _, p := range v.frames {
		ts := uint32(int64(round)*v.period.Milliseconds() + p.PTSMs)
		if v.codec == "mp3" {
			pub.Send(w.Msg{Type: w.TypeAudio, Stream: w.MediaStream, Timestamp: ts, Payload: append([]byte{0x2f}, p.Data...)}, 6)
			continue
		}
		flags := byte(0xa3)
		if p.Key {
			flags = 0x93
		}
		payload := append(append([]byte{flags}, v.codec...), p.Data...)
		pub.Send(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Timestamp: ts, Payload: payload}, 7)
	}
}

// receive 逐帧核对实收数据，去掉 RTMP 头后交给独立解码器。
func (v rtmpVariant) receive(t *testing.T, player *w.Session, round int, data []byte) []byte {
	n := 0
	player.Drain("live", w.Quiet(rtmpQuiet), w.StopAfter(func(m w.Message) bool {
		if m.Type != w.TypeVideo && m.Type != w.TypeAudio {
			return false
		}
		p := m.Payload
		if v.codec == "mp3" {
			// 官方 getAudioRtmpFlags 对 FLV 无法表示的 48 kHz 返回零。仍须独立解码 MP3 载荷。
			if m.Type != w.TypeAudio || len(p) < 2 || p[0] != 0 {
				t.Fatalf("MP3 头异常 %x", p[:min(8, len(p))])
			}
			p = p[1:]
		} else {
			if m.Type != w.TypeVideo || len(p) <= 5 || string(p[1:5]) != v.codec || p[0]&0x8f != 0x81 {
				t.Fatalf("视频头异常 %x", p[:min(8, len(p))])
			}
			p = p[5:]
			data = binary.LittleEndian.AppendUint32(data, uint32(len(p)))
			data = binary.LittleEndian.AppendUint64(data, uint64(round*len(v.frames)+n))
		}
		if n >= len(v.frames) || !bytes.Equal(p, v.frames[n].Data) {
			t.Fatalf("第 %d 批第 %d 帧不符，实收 %d 字节，头 %x", round, n, len(p), p[:min(16, len(p))])
		}
		data = append(data, p...)
		n++
		return false
	}))
	if player.Err() != nil || player.Closed() || n != len(v.frames) {
		t.Fatalf("第 %d 批收到 %d/%d，断开 %v，错误 %v", round, n, len(v.frames), player.Closed(), player.Err())
	}
	return data
}

// decode 核对完整实收流的编码、轨道参数和解码帧数，解码错误不能混入金样。
func (v rtmpVariant) decode(t *testing.T, data []byte) string {
	format := "ivf"
	if v.codec == "mp3" {
		format = "mp3"
	}
	cmd := exec.CommandContext(t.Context(), "ffprobe", "-v", "error", "-f", format, "-i", "pipe:0", "-count_frames", "-show_entries", "stream=codec_name,width,height,sample_rate,channels,nb_read_frames", "-of", "csv=p=0")
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.CombinedOutput()
	got := strings.TrimSpace(string(out))
	want := fmt.Sprintf("%s,%d", v.want, len(v.frames)*variantRounds)
	if err != nil || got != want {
		t.Fatalf("ffprobe %v，期望 %s，实际 %s", err, want, got)
	}
	t.Logf("解码 %v %s", variantRounds*v.period, got)
	return got
}

// TestRTMPVariantTracks 检查关闭静音补轨后纯视频订阅的首批报文。后续每帧都可解码也不能掩盖多余的 AAC 配置。
func TestRTMPVariantTracks(t *testing.T) {
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "推拉三路关闭静音补轨的纯视频", Start: harness.StartOptions{
		ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtmp", "directProxy", "0"), hlsOverlay("protocol", "add_mute_audio", "0"), hlsOverlay("protocol", "modify_stamp", "0")},
	}})
	for _, v := range []rtmpVariant{
		{codec: "av01", file: "av1_320x240_10.ivf"},
		{codec: "vp08", file: "vp8_320x240_15.ivf"},
		{codec: "vp09", file: "vp9_320x240_15.ivf"},
	} {
		c.Doc(v.codec, func(srv harness.Server) (any, error) {
			v.frames = rtcProbePackets(t, v.file)
			return v.initialTracks(t, srv), nil
		})
	}
}

// initialTracks 记录一个 GOP 内音视频消息和元数据声明，识别只在订阅瞬间额外出现一次的音频包。
func (v rtmpVariant) initialTracks(t *testing.T, srv harness.Server) map[string]int {
	stream := "initial-" + v.codec
	pub := rtmpPublisher(t, srv, stream)
	defer pub.Close()
	v.prime(t, pub)
	v.send(pub, 0)
	variantOnline(t, srv, stream, true)
	player, err := w.Dial(harness.ServerAddr(srv, srv.Ports().RTMP))
	if err != nil {
		t.Fatal(err)
	}
	defer player.Close()
	player.Setup()
	player.SendCmd(0, w.CreateStreamCmd(2))
	player.Drain("create")
	player.SendCmd(w.MediaStream, w.PlayCmd(4, stream))
	counts := map[string]int{"audio": 0, "video": 0, "audiocodecid": 0, "audiosamplerate": 0}
	player.Drain("play", w.Quiet(rtmpQuiet), w.StopAfter(func(m w.Message) bool {
		switch m.Type {
		case w.TypeAudio:
			counts["audio"]++
			t.Logf("%s 额外音频头 %x", v.codec, m.Payload[:min(8, len(m.Payload))])
		case w.TypeVideo:
			counts["video"]++
		case w.TypeData:
			for _, key := range []string{"videocodecid", "audiocodecid", "audiosamplerate"} {
				if bytes.Contains(m.Payload, []byte(key)) {
					counts[key]++
				}
			}
		}
		return false
	}))
	if !player.Saw("NetStream.Play.Start") || player.Err() != nil || counts["videocodecid"] == 0 || counts["video"] == 0 {
		t.Fatalf("订阅失败 %v %v", player.Err(), counts)
	}
	return counts
}
