package conformance

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

const (
	// 故意把入站 PT 和出站动态 PT 分开，并缩小 MTU，避免把直通误判成重封装。
	extPT  = 112
	extMTU = 200
	// 预热帧让 JPEG 等轨道先算出帧率，拉流端会清空旧 GOP 后再接收测试数据。
	extWarm = 12
	extIdle = 600 * time.Millisecond
	// 在首帧前观察是否错误地提前发出了未经确认的声道信息。
	mpaBeforeFrame = 200 * time.Millisecond
)

type extSample struct {
	name, file, mapping string
	clock               uint32
	bad                 []byte
}

type extCapture struct {
	SDP     string         `json:"sdp"`
	Input   []rtpDepInput  `json:"input"`
	Packets []rtpCapPacket `json:"packets"`
}

// extSamples 列出素材和专用畸形包，异常后继续发完整帧，才能观察恢复情况。
func extSamples() []extSample {
	return []extSample{
		{"opus", "libopus.audio", "opus/48000/2", 48000, []byte{0xff}},
		{"mp3", "libmp3lame.audio", "MP3/48000/2", 48000, []byte{0, 0, 1}},
		{"mp2", "mp2.audio", "MPA/90000", 90000, []byte{0, 0, 1}},
		{"l16", "pcm_s16be.audio", "L16/48000/2", 48000, []byte{1, 2, 3}},
		{"vp8", "libvpx.ivf", "VP8/90000", 90000, []byte{0x80, 0x80}},
		{"vp9", "libvpx-vp9.ivf", "VP9/90000", 90000, []byte{0x28}},
		{"av1", "libaom-av1.ivf", "AV1/90000", 90000, []byte{0x20, 0xff}},
		{"jpeg", "jpeg.jpg", "JPEG/90000", 90000, []byte{0, 0, 0, 0, 1, 255, 12, 8, 0, 0, 0, 64, 1}},
	}
}

// payload 直接按固定素材的容器边界取第一帧，避免用待测打包器构造官方版输入。
// IVF 头共 44 字节，Opus 的第三个 Ogg 页首包位于 176，MPEG 每帧 384 字节。
func (s extSample) payload(t *testing.T) []byte {
	data, err := os.ReadFile(filepath.Join(rtpCapMediaDir, "ext-"+s.file))
	if err != nil {
		t.Fatal(err)
	}
	switch s.name {
	case "opus":
		return data[176 : 176+587]
	case "l16":
		return data[:960]
	case "mp2", "mp3":
		return append(make([]byte, 4), data[:384]...)
	case "vp8":
		return append([]byte{0x90, 0xf0, 5, 1, 0}, data[44:]...)
	case "vp9":
		return append([]byte{0x2c, 0, 2}, data[44:]...)
	case "av1":
		// 跳过时间分隔符，给序列头和帧 OBU 填写 W=2、N=1 和第一段长度。
		return append([]byte{0x28, 12}, data[46:]...)
	case "jpeg":
		// 此样片只带一张表，DRI 设为大于整幅 MCU 数的间距，不需额外插入 RST。
		head := []byte{0, 0, 0, 0, 0x41, 255, 12, 8, 0, 64, 255, 255, 0, 0, 0, 64}
		return append(append(head, data[43:107]...), data[560:len(data)-2]...)
	}
	t.Fatalf("未知素材 %s", s.name)
	return nil
}

// sdp 指定音频或视频类型和时钟，使握手按相同编码建轨。
func (s extSample) sdp() string {
	typ := "audio"
	if strings.HasSuffix(s.file, ".ivf") || s.name == "jpeg" {
		typ = "video"
	}
	return (rtpDepScenario{media: typ, pt: extPT, attrs: fmt.Sprintf("a=rtpmap:%d %s\r\n", extPT, s.mapping)}).pushSDP()
}

// TestRTPExtGolden 在两端关闭直通后逐包核对，Go 端还单独验证编解码器。
func TestRTPExtGolden(t *testing.T) {
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if target != harness.TargetGo && target != harness.TargetOracle {
		t.Skip("需要本地覆盖 rtsp.directProxy 和 MTU")
	}
	if target == harness.TargetGo {
		t.Run("rtsp", func(t *testing.T) {
			runExtRTSP(t)
		})
		runExtCases(t, "")
		return
	}
	runExtRTSP(t)
}

// runExtRTSP 让推流和拉流共用一台关闭直通的服务器，避免把原样转发误判为重封装。
func runExtRTSP(t *testing.T) {
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		{Section: "protocol", Key: "add_mute_audio", Value: "0"},
		{Section: "protocol", Key: "modify_stamp", Value: "0"},
		{Section: "rtsp", Key: "directProxy", Value: "0"},
		{Section: "rtsp", Key: "lowLatency", Value: "1"},
		{Section: "rtp", Key: "audioMtuSize", Value: fmt.Sprint(extMTU)},
		{Section: "rtp", Key: "videoMtuSize", Value: fmt.Sprint(extMTU)},
	}})
	runExtCases(t, fmt.Sprintf("127.0.0.1:%d", srv.Ports().RTSP))
}

// runExtCases 对每种编码使用独立流名，复用正常、异常和丢包三套输入。
func runExtCases(t *testing.T, addr string) {
	for _, s := range extSamples() {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			for _, mode := range s.modes() {
				t.Run(mode, func(t *testing.T) { s.check(t, addr, mode) })
			}
		})
	}
}

// modes 只给对应编码增加边界输入，避免一个用例覆盖不到实际要测的字段。
func (s extSample) modes() []string {
	modes := []string{"normal", "malformed", "loss"}
	switch s.name {
	case "av1":
		return append(modes, "outer8", "outer9", "outer10", "inner8", "inner9", "inner10", "outerShort", "innerShort",
			"split", "outerSplit8", "outerSplit9", "innerSplit8", "innerSplit9")
	case "vp9":
		return append(modes, "sid5", "sidMixed", "sidPictureID", "sidFragments", "sidTruncated")
	case "jpeg":
		return append(modes, "width0", "height0", "both0")
	}
	return modes
}

// check 逐字比较输入、SDP 和逐包输出。只有官方版有权录制。
func (s extSample) check(t *testing.T, addr, mode string) {
	dir := filepath.Join(rtpDepGoldenDir, "ext")
	if mode == "normal" {
		dir = rtpCapGoldenDir
	}
	path := filepath.Join(dir, "ext_"+s.name+"_"+mode+".json")
	if addr == "" {
		s.replay(t, path, mode)
		return
	}
	got := s.capture(t, addr, mode)
	raw, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	if os.Getenv("ZLM_RECORD") == "1" {
		if err := os.WriteFile(path, raw, 0644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, want) {
		t.Fatalf("与 %s 不一致", path)
	}
}

// capture 先把轨道推到就绪，再在同一连接中采集测试段，隔离拉流握手时间差。
func (s extSample) capture(t *testing.T, addr, mode string) extCapture {
	url := "rtsp://" + addr + "/live/ext_" + s.name + mode
	pub, err := rtspwire.NewPublisher(addr, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	if !pub.Announce(s.sdp()) || pub.SetupAll(s.sdp()) != 1 || !pub.Record() {
		t.Fatalf("推流失败 %+v", pub.Steps)
	}
	payload := s.payload(t)
	extSend(t, pub, s.warmup(payload))
	p, err := rtspwire.NewPlayer(addr, url)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	sdp, base, err := p.Describe()
	if err != nil {
		t.Fatal(err)
	}
	ch, err := p.Setup(joinControl(base, rtsp.ParseSDP(sdp).Tracks[1].Control), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Play(base); err != nil {
		t.Fatal(err)
	}
	extRead(t, p, ch)
	input := s.inputs(payload, mode)
	extSend(t, pub, input)
	packets := extRead(t, p, ch)
	if len(packets) == 0 {
		t.Fatalf("没有输出 %s", sdp)
	}
	return extCapture{SDP: sdp, Input: input, Packets: packets}
}

// inputs 在两组正常帧中间插入异常，使用固定的 40ms 帧间距。
func (s extSample) inputs(payload []byte, mode string) []rtpDepInput {
	b := rtpDepBuilder{seq: rtpDepSeqBase + extWarm}
	for i := range 5 {
		ts := uint32(extWarm+i+1) * s.clock / 25
		if s.name == "vp9" && strings.HasPrefix(mode, "sid") {
			extSID(&b, ts, payload[3:], mode, i)
			continue
		}
		if s.name == "jpeg" && i == 2 && (mode == "width0" || mode == "height0" || mode == "both0") {
			b.add(ts, true, extJPEGDimensions(payload, mode))
			continue
		}
		if mode == "malformed" && s.name == "av1" && i == 1 {
			// W=0 时每段都带长度，末包省略 marker，让后一时间戳触发刷新。
			raw := append([]byte{0x08}, payload[1:14]...)
			raw = binary.AppendUvarint(raw, uint64(len(payload)-14))
			b.add(ts, false, append(raw, payload[14:]...))
			continue
		}
		if i == 2 && mode == "malformed" {
			b.add(ts, true, nil)
			b.add(ts, true, s.bad)
			if s.name == "av1" {
				b.add(ts, true, []byte{0x18, 10, 3, 1})
			}
			continue
		}
		if i == 2 && mode == "loss" {
			s.dropMiddle(&b, ts, payload)
			continue
		}
		if i == 2 && s.name == "av1" && mode != "normal" {
			extAV1Length(&b, ts, payload, mode)
			continue
		}
		b.add(ts, true, payload)
	}
	return b.inputs
}

// extAV1Length 只改变第三帧长度字段的编码或分包方式，让前后帧能验证丢弃和恢复。
func extAV1Length(b *rtpDepBuilder, ts uint32, payload []byte, mode string) {
	// 样片首个元素含一个字节的 OBU 头、一个长度字节和十个数据字节。
	seq, body := payload[2:14], payload[14:]
	if mode == "split" {
		b.add(ts, false, append([]byte{0x18}, seq...))
		b.add(ts, true, append([]byte{0x10}, body...))
		return
	}
	size := extAV1Size(mode)
	switch mode {
	case "outerShort":
		b.add(ts, true, append([]byte{0x28}, size...))
	case "innerShort":
		b.add(ts, true, append([]byte{0x18, seq[0]}, size...))
	case "outer8", "outer9", "outer10":
		b.add(ts, true, append(append([]byte{0x28}, size...), payload[2:]...))
	case "inner8", "inner9", "inner10":
		h := []byte{0x28, byte(len(seq) - 1 + len(size)), seq[0]}
		b.add(ts, true, append(append(h, size...), payload[4:]...))
	case "outerSplit8", "outerSplit9":
		// W=0 时即使只有一个元素，也要在包头后显式写出元素长度。
		b.add(ts, false, append(append([]byte{0x08}, size...), seq...))
		b.add(ts, true, append([]byte{0x10}, body...))
	case "innerSplit8", "innerSplit9":
		// 跨包拆开内层长度，Y/Z 衔接两个分片，尾包再带完整帧体。
		b.add(ts, false, append([]byte{0x58, seq[0]}, size[:4]...))
		h := []byte{0xa0, byte(len(size) - 4 + len(seq) - 2)}
		b.add(ts, true, append(append(h, size[4:]...), payload[4:]...))
	}
}

// extAV1Size 按样本指定的宽度补零高位，不用待测编码器生成输入。
func extAV1Size(mode string) []byte {
	n := 8
	switch {
	case strings.HasSuffix(mode, "9"):
		n = 9
	case strings.HasSuffix(mode, "10"):
		n = 10
	}
	size := bytes.Repeat([]byte{0x80}, n)
	if strings.HasPrefix(mode, "outer") {
		size[0] |= 12
	} else {
		size[0] |= 10
	}
	if !strings.HasSuffix(mode, "Short") {
		size[n-1] = 0
	}
	return size
}

// extJPEGDimensions 只清零指定的块数，避免改变后续正常帧的宽高。
func extJPEGDimensions(payload []byte, mode string) []byte {
	image := bytes.Clone(payload)
	if mode != "height0" {
		image[6] = 0
	}
	if mode != "width0" {
		image[7] = 0
	}
	return image
}

// extSID 改写 VP9 描述符，保持原帧不变，分别检查层号、可选字段、分片与坏头后的恢复。
func extSID(b *rtpDepBuilder, ts uint32, frame []byte, mode string, i int) {
	head := []byte{0x2c, 0x0a, 2}
	switch mode {
	case "sidMixed":
		head[1] = []byte{8, 10, 12, 14, 8}[i]
	case "sidPictureID":
		// 覆盖短长帧号、灵活模式、参考帧索引、分辨率以及时域层和依赖位。
		head = [][]byte{
			{0xac, 0x7f, 0x0a, 2},
			{0xac, 0x80, 0x0e, 0xfd, 2},
			{0xbc, 0x81, 0, 0x0e},
			{0xfc, 1, 0x0c, 3, 5, 6},
			{0xae, 0xff, 0xff, 0x0e, 2, 0x10, 0, 96, 0, 64},
		}[i]
	case "sidFragments":
		// B/E 按分片位置设置，反转 RTP marker 检验哪一位真的控制帧边界。
		split := len(frame) / 2
		b.add(ts, true, append([]byte{0x28, 14, 2}, frame[:split]...))
		b.add(ts, false, append([]byte{0x24, 14, 2}, frame[split:]...))
		return
	case "sidTruncated":
		if i == 2 {
			// 依次截断帧号、层号、TL0 索引、帧体、参考索引和分辨率，再发孤立尾片。
			for _, bad := range [][]byte{
				{0xac}, {0xac, 0x80}, {0xac, 0x80, 1}, {0x2c, 10}, {0x2c, 10, 2},
				{0xfc, 1, 14, 3}, {0xae, 1, 14, 2, 0x10, 0, 96}, {0x24, 14, 2, 1},
			} {
				b.add(ts, true, bad)
			}
			return
		}
	}
	b.add(ts, true, append(head, frame...))
}

// extSend 按金样指定的序号发送，缺包后的等待沿用排序缓存的超时设置。
func extSend(t *testing.T, pub *rtspwire.Publisher, in []rtpDepInput) {
	for _, pkt := range in {
		// 只有 RTP 头的交织包会在 RTSP 层被断开。用合法的单字节 padding 让空载真正送达解包器。
		if pkt.Payload == "" {
			if err := pub.SendInterleaved(0, extPadded(pkt)); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := sendDepInput(pub, extPT, pkt); err != nil {
			t.Fatal(err)
		}
	}
}

// extRead 等到连接空闲才结束；随机 SSRC、绝对序号和起始时间戳不参与比较。
func extRead(t *testing.T, p *rtspwire.Player, ch int) []rtpCapPacket {
	var out []rtpCapPacket
	var baseSeq uint16
	var baseTS uint32
	for {
		f, err := p.ReadFrame(extIdle)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return out
			}
			t.Fatal(err)
		}
		if f.Channel != ch {
			continue
		}
		h := f.Data
		if len(h) < 12 || len(h) > extMTU || h[0] != 0x80 || int(h[1]&127) == extPT {
			t.Fatalf("无效 RTP 长度 %d 头 %x", len(h), h[:min(12, len(h))])
		}
		seq := binary.BigEndian.Uint16(h[2:])
		ts := binary.BigEndian.Uint32(h[4:])
		if len(out) == 0 {
			baseSeq = seq
			baseTS = ts
		}
		out = append(out, rtpCapPacket{Marker: h[1]&128 != 0, PT: int(h[1] & 127), SeqDiff: int(seq - baseSeq), TSDiff: int64(int32(ts - baseTS)), Payload: hex.EncodeToString(h[12:])})
	}
}

// dropMiddle 只发送首尾两段，让连续序号中间真正缺一个包，独立检验分片恢复。
func (s extSample) dropMiddle(b *rtpDepBuilder, ts uint32, payload []byte) {
	const end = 256
	first := bytes.Clone(payload[:128])
	var tail []byte
	switch s.name {
	case "vp8":
		tail = []byte{0}
	case "vp9":
		first[0] &^= 4
		tail = []byte{4}
	case "av1":
		first[0] |= 0x40
		tail = []byte{0x90}
	case "mp2", "mp3":
		tail = []byte{0, 0, 0, end - 4}
	case "jpeg":
		tail = bytes.Clone(payload[:12])
		tail[3] = end - 80
	}
	b.add(ts, false, first)
	b.lose()
	b.add(ts, true, append(tail, payload[end:]...))
}

// extPadded 只写入一个填充字节，声明无有效载荷。
func extPadded(pkt rtpDepInput) []byte {
	b := rtpDepPacket(extPT, pkt, []byte{1})
	b[0] |= 0x20
	return b
}

// warmup 为两端提供一致的预热输入，避免音频延迟和 VP9 帧号不一致。
func (s extSample) warmup(payload []byte) []rtpDepInput {
	b := rtpDepBuilder{seq: rtpDepSeqBase}
	for i := range extWarm {
		b.add(uint32(i+1)*s.clock/25, true, payload)
	}
	return b.inputs
}

// TestMPADescribe 先发 DESCRIBE，再送真实立体声首帧，不能把缺省的单声道写入播放端 SDP。
func TestMPADescribe(t *testing.T) {
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtsp", "directProxy", "0"), hlsOverlay("protocol", "add_mute_audio", "0")}})
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	raw := "rtsp://" + addr + "/live/firstmpa"
	samples := extSamples()
	i := slices.IndexFunc(samples, func(s extSample) bool { return s.name == "mp2" })
	if i < 0 {
		t.Fatal("缺少 MP2 样本")
	}
	sample := samples[i]
	pub, err := rtspwire.NewPublisher(addr, raw)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = pub.Close() // 尽力清理：断开发布连接
	}()
	if !pub.Announce(sample.sdp()) || pub.SetupAll(sample.sdp()) != 1 || !pub.Record() {
		t.Fatal(pub.Steps)
	}
	c, err := rtspwire.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = c.Close() // 尽力清理：断开播放连接
	}()
	if err := c.Write(rtspwire.Request("DESCRIBE", raw, 1, nil, "")); err != nil {
		t.Fatal(err)
	}
	var timeout net.Error
	if r, err := c.ReadResponse(mpaBeforeFrame); !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("未收首帧就答复 %v %+v", err, r)
	}
	extSend(t, pub, sample.warmup(sample.payload(t)))
	r, err := c.ReadResponse(rtpCapIdle)
	if err != nil || r.Status != 200 || !strings.Contains(r.Body, "MPA/90000/2") {
		t.Fatalf("首帧后的描述 %v %+v", err, r)
	}
}
