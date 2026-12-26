package conformance

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

const (
	// rtpDepGoldenDir 是畸形输入对照的金样目录（相对 conformance 目录）。
	rtpDepGoldenDir = "../testdata/golden/rtp/depacketize"
	// rtpDepGapPause 是丢包缺口之后、发下一个包之前的等待时间：官方版的排序缓存在缺口超过 1 秒才放弃等待，
	// 所以缺口后的第一个包要晚于上次输出 1 秒以上到达，才会被立刻放行。
	rtpDepGapPause = 1300 * time.Millisecond
	// rtpDepFLVIdle 是 FLV 流这么久没有新数据就认为推完了。
	rtpDepFLVIdle = 3 * time.Second
	// flvHeaderSize 是 FLV 文件头加第一个 PreviousTagSize 的长度。
	flvHeaderSize = 13
	// flvTagHeaderSize 是 FLV 标签头长度。
	flvTagHeaderSize = 11
	// flvTagScript 是 FLV 脚本标签类型，里面是元数据，不进金样。
	flvTagScript = 18
	// flvTagAudio 是 FLV 音频标签类型。
	flvTagAudio = 8
	// rtpDepSeqBase 是构造的 RTP 流的起始序号。
	rtpDepSeqBase = 1000
	// rtpDepSSRC 是构造的 RTP 流的同步源。
	rtpDepSSRC = 0x0badcafe
	// rtpDepFrameTS 是相邻两帧的 RTP 时间戳差（90kHz 下约 66 毫秒）。
	rtpDepFrameTS = 5940
	// rtpDepSacrificeByte 是音频牺牲包的内容字节。
	rtpDepSacrificeByte = 0xee
	// rtpDepReaderWait 是等拉流端接上（读者数变成 1）的最长时间。
	rtpDepReaderWait = 15 * time.Second
	// rtpDepPollInterval 是轮询读者数的间隔。
	rtpDepPollInterval = 50 * time.Millisecond
	// rtpDepH264SPS 和 rtpDepH264PPS 是 H.264 的 sprop-parameter-sets（base64）。
	rtpDepH264SPS = "Z2QADKzZQUH7ARAAAAMAEAAAAwHg8UKZYA=="
	rtpDepH264PPS = "aOvjyyLA"
	// 三种编码 SDP 里的 rtpmap 与 fmtp 行。
	rtpDepH264SDPAttrs = "a=rtpmap:96 H264/90000\r\na=fmtp:96 packetization-mode=1; profile-level-id=64000C; " +
		"sprop-parameter-sets=" + rtpDepH264SPS + "," + rtpDepH264PPS + "\r\n"
	rtpDepH265SDPAttrs = "a=rtpmap:96 H265/90000\r\na=fmtp:96 sprop-vps=QAEMAf//AWAAAAMAkAAAAwAAAwA8lZgJ; " +
		"sprop-sps=QgEBAWAAAAMAkAAAAwAAAwA8oAoIDxZZWaSTK8BaAgAAAwACAAADAB4Q; sprop-pps=RAHBcrRiQA==\r\n"
	rtpDepAACSDPAttrs = "a=rtpmap:96 mpeg4-generic/8000/1\r\na=fmtp:96 streamtype=5;profile-level-id=1;mode=AAC-hbr;" +
		"sizelength=13;indexlength=3;indexdeltalength=3;config=1588\r\n"
)

// rtpDepInput 是构造的一个输入 RTP 包。PauseMS 是发这个包之前等待的毫秒数。
type rtpDepInput struct {
	Seq     uint16 `json:"seq"`
	TS      uint32 `json:"ts"`
	Marker  bool   `json:"marker"`
	Payload string `json:"payload"`
	PauseMS int    `json:"pause_ms,omitempty"`
}

// rtpDepGolden 是一个畸形输入用例的金样：推给官方版的 SDP 和包，加上官方版解包后封装出来的 FLV 标签。
type rtpDepGolden struct {
	PushSDP string        `json:"push_sdp"`
	PT      int           `json:"pt"`
	Input   []rtpDepInput `json:"input"`
	// Status 是 HTTP-FLV 拉流的状态码：流一直没有出现时官方版等满 maxStreamWaitMS 后回 404，此时 Output 为空。
	Status int      `json:"flv_status"`
	Output []flvTag `json:"output"`
}

// rtpDepScenario 描述一个用例：名字、媒体类型、SDP 里的属性行、输入包的构造函数。
type rtpDepScenario struct {
	name  string
	media string // "video" 或 "audio"
	pt    int
	attrs string
	build func(b *rtpDepBuilder)
	// sacrifice 是开头牺牲包的个数（音频用例才有）。
	sacrifice int
}

// rtpDepBuilder 按顺序累积输入包，并提供“丢包”（序号跳过）动作。
type rtpDepBuilder struct {
	tsBase uint32 // 加在之后每个包时间戳上的偏移
	seq    uint16
	pause  int
	inputs []rtpDepInput
}

// add 追加一个包；包之前如果登记过暂停，把它记在这个包上。
func (b *rtpDepBuilder) add(ts uint32, marker bool, payload []byte) {
	b.inputs = append(b.inputs, rtpDepInput{Seq: b.seq, TS: ts + b.tsBase, Marker: marker, Payload: hex.EncodeToString(payload), PauseMS: b.pause})
	b.seq++
	b.pause = 0
}

// lose 表示丢掉下一个包：序号跳过，缺口之后的包要等排序缓存放弃等待，所以顺带登记一次暂停。
func (b *rtpDepBuilder) lose() {
	b.seq++
	b.pause = int(rtpDepGapPause / time.Millisecond)
}

// rtpDepNAL 生成一个 NAL：先是 head，后面补固定模式的数据，总长 n。
func rtpDepNAL(head []byte, n int) []byte {
	out := slices.Clone(head)
	for i := len(head); i < n; i++ {
		out = append(out, byte(i*7+3))
	}
	return out
}

// rtpDepFUA 把 H.264 的 nal 切成 FU-A 包的负载，每包数据最多 size 字节。
func rtpDepFUA(nal []byte, size int) [][]byte {
	var out [][]byte
	data := nal[1:]
	for off := 0; off < len(data); off += size {
		n := min(size, len(data)-off)
		h := nal[0] & 0x1f
		if off == 0 {
			h |= 0x80
		}
		if off+n == len(data) {
			h |= 0x40
		}
		out = append(out, append([]byte{nal[0]&0xe0 | 28, h}, data[off:off+n]...))
	}
	return out
}

// rtpDepFUH265 把 H.265 的 nal 切成 FU 包的负载。
func rtpDepFUH265(nal []byte, size int) [][]byte {
	var out [][]byte
	typ := nal[0] >> 1 & 0x3f
	data := nal[2:]
	for off := 0; off < len(data); off += size {
		n := min(size, len(data)-off)
		f := typ
		if off == 0 {
			f |= 0x80
		}
		if off+n == len(data) {
			f |= 0x40
		}
		out = append(out, append([]byte{49 << 1, nal[1], f}, data[off:off+n]...))
	}
	return out
}

// rtpDepAggregate 把多个 NAL 打成聚合包负载：head 是包头（H.264 一个字节 24，H.265 两个字节），每个 NAL 前加两字节长度。
func rtpDepAggregate(head []byte, nals ...[]byte) []byte {
	out := slices.Clone(head)
	for _, n := range nals {
		out = binary.BigEndian.AppendUint16(out, uint16(len(n)))
		out = append(out, n...)
	}
	return out
}

// rtpDepAAC 生成 AAC 包负载：一个或多个 AU，每个 AU 带 16 位 AU-header。
func rtpDepAAC(aus ...[]byte) []byte {
	out := binary.BigEndian.AppendUint16(nil, uint16(16*len(aus)))
	for _, a := range aus {
		out = binary.BigEndian.AppendUint16(out, uint16(len(a)<<3))
	}
	for _, a := range aus {
		out = append(out, a...)
	}
	return out
}

// rtpDepFrameFU 追加一帧大 NAL 的分片包（split 是 H.264 或 H.265 的切片函数），lost 里列出要丢掉的分片序号。
func rtpDepFrameFU(b *rtpDepBuilder, split func([]byte, int) [][]byte, ts uint32, nal []byte, lost ...int) {
	parts := split(nal, 1000)
	for i, p := range parts {
		if slices.Contains(lost, i) {
			b.lose()
			continue
		}
		b.add(ts, i == len(parts)-1, p)
	}
}

// rtpDepH264Scenarios 是 H.264 的畸形输入用例。坏长度的 STAP-A、不支持的类型这两种不放进来：
// 官方版里它们之后拉流端能不能收到前一组关键帧取决于接入时机，结果不可重复。每个用例都以一个 STAP-A（SPS+PPS）开头。
// 允许超长：表驱动列出全部用例，拆开反而不便对照
func rtpDepH264Scenarios() []rtpDepScenario {
	sps, err := base64.StdEncoding.DecodeString(rtpDepH264SPS)
	if err != nil {
		panic(err) // 常量，解码失败是代码错误
	}
	pps, err := base64.StdEncoding.DecodeString(rtpDepH264PPS)
	if err != nil {
		panic(err) // 常量，解码失败是代码错误
	}
	idr := func() []byte { return rtpDepNAL([]byte{0x65, 0x88}, 3000) }
	pframe := func() []byte { return rtpDepNAL([]byte{0x41, 0x9a}, 200) }
	fu := func(b *rtpDepBuilder, ts uint32, nal []byte, lost ...int) {
		rtpDepFrameFU(b, rtpDepFUA, ts, nal, lost...)
	}
	mk := func(name string, f func(b *rtpDepBuilder)) rtpDepScenario {
		return rtpDepScenario{name: name, media: "video", pt: 96, attrs: rtpDepH264SDPAttrs, build: func(b *rtpDepBuilder) {
			b.add(0, false, rtpDepAggregate([]byte{24}, sps, pps))
			f(b)
		}}
	}
	s := uint32(rtpDepFrameTS)
	return []rtpDepScenario{
		mk("h264_ok_fu_then_p", func(b *rtpDepBuilder) {
			fu(b, s, idr())
			b.add(2*s, true, pframe())
		}),
		mk("h264_lost_fu_middle", func(b *rtpDepBuilder) {
			fu(b, s, idr(), 1)
			b.add(2*s, true, pframe())
			b.add(3*s, true, pframe())
			fu(b, 4*s, idr())
			b.add(5*s, true, pframe())
		}),
		mk("h264_lost_fu_start", func(b *rtpDepBuilder) {
			fu(b, s, idr(), 0)
			b.add(2*s, true, pframe())
			fu(b, 3*s, idr())
			b.add(4*s, true, pframe())
		}),
		mk("h264_lost_fu_end", func(b *rtpDepBuilder) {
			fu(b, s, idr(), 2)
			b.add(2*s, true, pframe())
			fu(b, 3*s, idr())
			b.add(4*s, true, pframe())
		}),
		mk("h264_lost_single_p", func(b *rtpDepBuilder) {
			fu(b, s, idr())
			b.add(2*s, true, pframe())
			b.lose()
			b.add(4*s, true, pframe())
			b.add(5*s, true, pframe())
			fu(b, 6*s, idr())
			b.add(7*s, true, pframe())
		}),
		mk("h264_stapa_multi_nal", func(b *rtpDepBuilder) {
			b.add(s, true, rtpDepAggregate([]byte{24}, sps, pps, rtpDepNAL([]byte{0x65, 0x88}, 300)))
			b.add(2*s, true, pframe())
		}),
		mk("h264_fu_too_short", func(b *rtpDepBuilder) {
			fu(b, s, idr())
			b.add(2*s, true, []byte{0x7c})
			b.add(3*s, true, pframe())
			fu(b, 4*s, idr())
		}),
		mk("h264_sei_and_p_only", func(b *rtpDepBuilder) {
			b.add(s, false, rtpDepNAL([]byte{0x06, 0x05}, 40))
			b.add(s, true, pframe())
			b.add(2*s, true, pframe())
		}),
	}
}

// rtpDepH265Scenarios 是 H.265 的畸形输入用例。
// 允许超长：表驱动列出全部用例，拆开反而不便对照
func rtpDepH265Scenarios() []rtpDepScenario {
	idr := func() []byte { return rtpDepNAL([]byte{0x26, 0x01, 0x88}, 3000) } // 类型 19：IDR_W_RADL
	pframe := func() []byte { return rtpDepNAL([]byte{0x02, 0x01, 0x9a}, 200) }
	vps, sps, pps := rtpDepNAL([]byte{0x40, 0x01}, 24), rtpDepNAL([]byte{0x42, 0x01}, 40), rtpDepNAL([]byte{0x44, 0x01}, 8)
	apHead := []byte{48 << 1, 1}
	fu := func(b *rtpDepBuilder, ts uint32, nal []byte, lost ...int) {
		rtpDepFrameFU(b, rtpDepFUH265, ts, nal, lost...)
	}
	mk := func(name string, f func(b *rtpDepBuilder)) rtpDepScenario {
		return rtpDepScenario{name: name, media: "video", pt: 96, attrs: rtpDepH265SDPAttrs, build: func(b *rtpDepBuilder) {
			b.add(0, false, rtpDepAggregate(apHead, vps, sps, pps))
			f(b)
		}}
	}
	s := uint32(rtpDepFrameTS)
	return []rtpDepScenario{
		mk("h265_ok_fu_then_p", func(b *rtpDepBuilder) {
			fu(b, s, idr())
			b.add(2*s, true, pframe())
		}),
		mk("h265_lost_fu_middle", func(b *rtpDepBuilder) {
			fu(b, s, idr(), 1)
			b.add(2*s, true, pframe())
			fu(b, 3*s, idr())
			b.add(4*s, true, pframe())
		}),
		mk("h265_ap_bad_length", func(b *rtpDepBuilder) {
			fu(b, s, idr())
			b.add(2*s, true, append(rtpDepAggregate(apHead, pframe()), 0xff, 0xff, 0x02))
			b.add(3*s, true, pframe())
			fu(b, 4*s, idr())
		}),
		mk("h265_unsupported_type", func(b *rtpDepBuilder) {
			fu(b, s, idr())
			b.add(2*s, true, rtpDepNAL([]byte{50 << 1, 0x01}, 30))
			b.add(3*s, true, pframe())
			fu(b, 4*s, idr())
		}),
		mk("h265_fu_too_short", func(b *rtpDepBuilder) {
			fu(b, s, idr())
			b.add(2*s, true, []byte{49 << 1, 1, 0xc0})
			b.add(3*s, true, pframe())
		}),
	}
}

// rtpDepAudioScenarios 是 AAC 和 G.711 的畸形输入用例。
// 允许超长：表驱动列出全部用例，拆开反而不便对照
func rtpDepAudioScenarios() []rtpDepScenario {
	au := func(n int) []byte { return rtpDepNAL([]byte{0x21}, n) }
	// 音频流只有一个包就会出现，拉流端接上之前的包会丢，所以每个用例以一个“牺牲包”开头：
	// 它只用来让流出现，发完后要等拉流端接上再发后面的包；牺牲包的内容全是 rtpDepSacrificeByte，输出里带这个字节的标签不进金样。
	aac := func(name string, f func(b *rtpDepBuilder)) rtpDepScenario {
		return rtpDepScenario{name: name, media: "audio", pt: 96, attrs: rtpDepAACSDPAttrs, build: func(b *rtpDepBuilder) {
			b.add(0, true, rtpDepAAC(bytes.Repeat([]byte{rtpDepSacrificeByte}, 50)))
			b.tsBase = 1024
			f(b)
		}, sacrifice: 1}
	}
	g711 := func(name string, f func(b *rtpDepBuilder)) rtpDepScenario {
		return rtpDepScenario{name: name, media: "audio", pt: 8, build: func(b *rtpDepBuilder) {
			b.add(0, false, bytes.Repeat([]byte{rtpDepSacrificeByte}, 160))
			b.add(160, false, bytes.Repeat([]byte{rtpDepSacrificeByte}, 160)) // G.711 要收到第二个时间戳才输出第一帧，流才会出现
			b.tsBase = 320
			f(b)
		}, sacrifice: 2}
	}
	return []rtpDepScenario{
		aac("aac_multi_au_one_packet", func(b *rtpDepBuilder) {
			b.add(0, true, rtpDepAAC(au(100), au(120), au(90)))
			b.add(3072, true, rtpDepAAC(au(110)))
		}),
		aac("aac_au_count_zero", func(b *rtpDepBuilder) {
			b.add(0, true, rtpDepAAC(au(100)))
			b.add(1024, true, []byte{0, 0, 0x01, 0x00, 0x21})
			b.add(2048, true, rtpDepAAC(au(100)))
		}),
		aac("aac_truncated_header", func(b *rtpDepBuilder) {
			b.add(0, true, rtpDepAAC(au(100)))
			b.add(1024, true, []byte{0, 48, 0x03, 0x00})
			b.add(2048, true, rtpDepAAC(au(100)))
		}),
		aac("aac_au_size_exceeds_packet", func(b *rtpDepBuilder) {
			b.add(0, true, rtpDepAAC(au(100)))
			b.add(1024, true, append([]byte{0, 16, 0x0f, 0xa0}, au(60)...))
			b.add(2048, true, rtpDepAAC(au(100)))
		}),
		aac("aac_adts_in_payload", func(b *rtpDepBuilder) {
			b.add(0, true, rtpDepAAC(append([]byte{0xff, 0xf1, 0x50, 0x40, 0x0c, 0x1f, 0xfc}, au(80)...)))
			b.add(1024, true, rtpDepAAC(au(100)))
		}),
		aac("aac_lost_packet", func(b *rtpDepBuilder) {
			b.add(0, true, rtpDepAAC(au(100)))
			b.lose()
			b.add(2048, true, rtpDepAAC(au(100)))
			b.add(3072, true, rtpDepAAC(au(100)))
		}),
		g711("g711a_lost_packet", func(b *rtpDepBuilder) {
			for i := range 4 {
				b.add(uint32(i)*160, false, rtpDepNAL(nil, 160))
			}
			b.lose()
			for i := 5; i < 9; i++ {
				b.add(uint32(i)*160, false, rtpDepNAL(nil, 160))
			}
		}),
		g711("g711a_big_packet", func(b *rtpDepBuilder) {
			b.add(0, false, rtpDepNAL(nil, 500))
			b.add(160, false, rtpDepNAL(nil, 160))
			b.add(320, false, rtpDepNAL(nil, 160))
		}),
	}
}

// pushSDP 生成推流用的 SDP。
func (s rtpDepScenario) pushSDP() string {
	return fmt.Sprintf("v=0\r\no=- 0 0 IN IP4 0.0.0.0\r\ns=t\r\nc=IN IP4 0.0.0.0\r\nt=0 0\r\nm=%s 0 RTP/AVP %d\r\n%sa=control:streamid=0\r\n",
		s.media, s.pt, s.attrs)
}

// flvTag 是 FLV 流里的一个标签（脚本标签不记）。时间戳是相对第一个标签的毫秒数。
type flvTag struct {
	Type int    `json:"type"`
	TS   int64  `json:"ts"`
	Data string `json:"data"`
}

// TestRTP_depacketizeGolden 向被测服务推构造好的、带丢包和畸形内容的 RTP 流，再用 HTTP-FLV 拉出来，
// 金样记录输入和官方版解包后封装出的标签。这样解包的容错和恢复规则以官方版实际行为为准。
func TestRTP_depacketizeGolden(t *testing.T) {
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{{Section: "protocol", Key: "add_mute_audio", Value: "0"}}})
	var all []rtpDepScenario
	all = append(all, rtpDepH264Scenarios()...)
	all = append(all, rtpDepH265Scenarios()...)
	all = append(all, rtpDepAudioScenarios()...)
	for _, sc := range all {
		t.Run(sc.name, func(t *testing.T) {
			checkDepGolden(t, sc.name, runDepScenario(t, srv, sc))
		})
	}
}

// runDepScenario 跑一个用例：拉流端先发起 HTTP-FLV 请求（官方版会等流出现），推流端依次发完所有输入包，最后收集 FLV 标签。
// 允许超长：推流、拉流、收尾三段要在同一个上下文里按顺序做完，拆开要传很多状态
func runDepScenario(t *testing.T, srv harness.Server, sc rtpDepScenario) *rtpDepGolden {
	t.Helper()
	b := &rtpDepBuilder{seq: rtpDepSeqBase}
	sc.build(b)
	addr := fmt.Sprintf("127.0.0.1:%d", srv.Ports().RTSP)
	ctx, cancel := context.WithTimeout(context.Background(), rtpCapPushTimeout)
	defer cancel()
	pub, err := rtspwire.NewPublisher(addr, "rtsp://"+addr+"/live/"+sc.name)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close() // 尽力清理：用例结束后的连接收尾
	sdp := sc.pushSDP()
	if !pub.Announce(sdp) || pub.SetupAll(sdp) != 1 || !pub.Record() {
		t.Fatalf("推流握手失败: %+v", pub.Steps)
	}
	flvURL := fmt.Sprintf("http://127.0.0.1:%d/live/%s.live.flv", srv.Ports().HTTP, sc.name)
	resCh := make(chan rtpDepFLV, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := pullFLV(ctx, flvURL)
		if err != nil {
			errCh <- err
			return
		}
		resCh <- res
	}()
	for i, p := range b.inputs {
		if sc.sacrifice > 0 && i == sc.sacrifice {
			waitReader(t, srv, sc.name)
		}
		if err := sendDepInput(pub, sc.pt, p); err != nil {
			t.Logf("推流连接已被对端关闭，停止发包: %v", err) // 官方版遇到某些畸形包会断开推流连接，这也是要记录的对外行为
			break
		}
	}
	select {
	case res := <-resCh:
		return &rtpDepGolden{PushSDP: sdp, PT: sc.pt, Input: b.inputs, Status: res.status, Output: dropSacrifice(res.tags)}
	case err := <-errCh:
		t.Fatalf("拉流失败: %v", err)
	case <-ctx.Done():
		t.Fatal("等拉流结束超时")
	}
	return nil
}

// waitReader 轮询 getMediaInfo，直到这路流的读者数不为 0（HTTP-FLV 拉流端已经接上）。
func waitReader(t *testing.T, srv harness.Server, stream string) {
	t.Helper()
	url := fmt.Sprintf("%s/index/api/getMediaInfo?secret=%s&schema=rtsp&vhost=__defaultVhost__&app=live&stream=%s", srv.HTTPBaseURL(), srv.Secret(), stream)
	deadline := time.Now().Add(rtpDepReaderWait)
	for time.Now().Before(deadline) {
		if n, err := readerCount(url); err == nil && n > 0 {
			return
		}
		time.Sleep(rtpDepPollInterval) // 轮询间隔，总期限由 deadline 限定
	}
	t.Fatal("等拉流端接上超时")
}

// readerCount 请求 getMediaInfo 并取出 totalReaderCount（所有协议的读者总数，HTTP-FLV 拉流端算在里面）。
func readerCount(url string) (int, error) {
	resp, err := http.Get(url)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close() // 尽力清理：读完后的连接收尾
	var body struct {
		ReaderCount int `json:"totalReaderCount"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return 0, err
	}
	return body.ReaderCount, nil
}

// sendDepInput 发一个输入包，发送失败（对端已关闭）时返回错误；包前有暂停就先等（要等官方版的排序缓存超时，时间是规则本身的一部分）。
func sendDepInput(pub *rtspwire.Publisher, pt int, p rtpDepInput) error {
	if p.PauseMS > 0 {
		time.Sleep(time.Duration(p.PauseMS) * time.Millisecond)
	}
	payload, err := hex.DecodeString(p.Payload)
	if err != nil {
		return err
	}
	return pub.SendInterleaved(0, rtpDepPacket(pt, p, payload))
}

// rtpDepFLV 是一次 HTTP-FLV 拉流的结果：状态码和解析出的标签。
type rtpDepFLV struct {
	status int
	tags   []flvTag
}

// pullFLV 拉 HTTP-FLV：官方版会等流出现后才回响应，所以可以先于推流发起；收到响应头后读到 rtpDepFLVIdle 内没有新数据为止，返回解析出的标签。
func pullFLV(ctx context.Context, url string) (rtpDepFLV, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return rtpDepFLV{}, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return rtpDepFLV{}, err
	}
	defer resp.Body.Close() // 尽力清理：读完后的连接收尾
	if resp.StatusCode != http.StatusOK {
		return rtpDepFLV{status: resp.StatusCode}, nil
	}
	idle := time.AfterFunc(rtpDepFLVIdle, cancel)
	defer idle.Stop()
	var raw []byte
	buf := make([]byte, 64<<10)
	for {
		n, err := resp.Body.Read(buf)
		raw = append(raw, buf[:n]...)
		if n > 0 {
			idle.Reset(rtpDepFLVIdle)
		}
		if err != nil {
			break // 空闲超时取消请求或对端关闭，都表示推完了
		}
	}
	tags, err := parseFLV(raw)
	return rtpDepFLV{status: resp.StatusCode, tags: tags}, err
}

// parseFLV 解析 FLV 数据，返回音视频标签；半个标签（收尾被截断）丢掉。时间戳换成相对第一个标签的增量。
func parseFLV(raw []byte) ([]flvTag, error) {
	if len(raw) < flvHeaderSize || string(raw[:3]) != "FLV" {
		return nil, fmt.Errorf("不是 FLV 数据，长度 %d", len(raw))
	}
	var tags []flvTag
	var base int64 = -1
	for pos := flvHeaderSize; pos+flvTagHeaderSize <= len(raw); {
		size := int(raw[pos+1])<<16 | int(raw[pos+2])<<8 | int(raw[pos+3])
		ts := int64(raw[pos+7])<<24 | int64(raw[pos+4])<<16 | int64(raw[pos+5])<<8 | int64(raw[pos+6])
		end := pos + flvTagHeaderSize + size
		if end+4 > len(raw) {
			break
		}
		if typ := int(raw[pos]); typ != flvTagScript {
			if base < 0 {
				base = ts
			}
			tags = append(tags, flvTag{Type: typ, TS: ts - base, Data: hex.EncodeToString(raw[pos+flvTagHeaderSize : end])})
		}
		pos = end + 4
	}
	return tags, nil
}

// dropSacrifice 去掉牺牲包产生的音频标签（标签数据里 AAC 头 2 字节、G.711 头 1 字节之后是牺牲字节）。
func dropSacrifice(tags []flvTag) []flvTag {
	var out []flvTag
	for _, tg := range tags {
		if tg.Type == flvTagAudio && (strings.HasPrefix(tg.Data, "af01ee") || strings.HasPrefix(tg.Data, "72ee")) {
			continue
		}
		out = append(out, tg)
	}
	return out
}

// rtpDepPacket 拼一个 RTP 包。
func rtpDepPacket(pt int, p rtpDepInput, payload []byte) []byte {
	h := make([]byte, 12, 12+len(payload))
	h[0] = 0x80
	h[1] = byte(pt)
	if p.Marker {
		h[1] |= 0x80
	}
	binary.BigEndian.PutUint16(h[2:], p.Seq)
	binary.BigEndian.PutUint32(h[4:], p.TS)
	binary.BigEndian.PutUint32(h[8:], rtpDepSSRC)
	return append(h, payload...)
}

// checkDepGolden 录制模式写金样，否则读金样并要求 JSON 文本完全相同。
func checkDepGolden(t *testing.T, name string, got *rtpDepGolden) {
	t.Helper()
	raw, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	path := filepath.Join(rtpDepGoldenDir, name+".json")
	if os.Getenv("ZLM_RECORD") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("没有金样 %s，请先用 ZLM_TARGET=oracle ZLM_RECORD=1 录制: %v", path, err)
	}
	if string(want) != string(raw) {
		t.Fatalf("实际 HTTP-FLV 和金样 %s 不一致", path)
	}
}

// TestRTPReorder 交换同一 IDR 的第二和第三片，恢复后的 FLV 必须与按序发送时逐字节相同。
func TestRTPReorder(t *testing.T) {
	srv := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("protocol", "add_mute_audio", "0")}})
	for _, sc := range append(rtpDepH264Scenarios(), rtpDepH265Scenarios()...) {
		if !strings.HasSuffix(sc.name, "_ok_fu_then_p") {
			continue
		}
		t.Run(sc.name, func(t *testing.T) {
			build := sc.build
			sc.build = func(b *rtpDepBuilder) {
				build(b)
				b.inputs[2], b.inputs[3] = b.inputs[3], b.inputs[2]
			}
			got := runDepScenario(t, srv, sc)
			path := filepath.Join(rtpDepGoldenDir, sc.name+".json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var want rtpDepGolden
			if err := json.Unmarshal(data, &want); err != nil {
				t.Fatal(err)
			}
			if got.Status != want.Status || len(got.Output) == 0 || !slices.Equal(got.Output, want.Output) {
				t.Fatalf("乱序后状态 %d，收到 %d 个标签，预期 %d 个", got.Status, len(got.Output), len(want.Output))
			}
		})
	}
}
