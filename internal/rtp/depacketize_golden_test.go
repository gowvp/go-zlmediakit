package rtp

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// depGoldenDir 是丢包与畸形输入的金样目录，由 conformance 的 TestRTP_depacketizeGolden 对官方版录制。
	depGoldenDir = "../../testdata/golden/rtp/depacketize"
	// flvTypeAudio 和 flvTypeVideo 是 FLV 标签类型。
	flvTypeAudio = 8
	flvTypeVideo = 9
	// flvAACRawHeader 是 AAC 原始帧标签的头两个字节（AAC、44k、16 位、立体声，包类型 1）。
	flvAACRawHeader = "\xaf\x01"
	// flvG711AHeader 是 G.711 A 律标签的头字节。
	flvG711AHeader = 0x72
	// depSacrificeByte 是音频用例开头牺牲包的内容字节，它产生的标签不进金样，这里也要去掉。
	depSacrificeByte = 0xee
	// flvAVCHeaderLen 是 H.264 编码帧标签的头长度：帧类型、包类型、3 字节 cts。
	flvAVCHeaderLen = 5
	// flvHEVCHeaderLen 是 H.265 编码帧标签（扩展 FLV）的头长度：标志、4 字节四字符码、3 字节 cts。
	flvHEVCHeaderLen = 8
	// flvKeyAVC 和 flvInterAVC 是 H.264 编码帧标签的第一个字节。
	flvKeyAVC   = 0x17
	flvInterAVC = 0x27
)

// depGolden 是一个金样：推给官方版的输入包，加上官方版用 HTTP-FLV 输出的标签。
type depGolden struct {
	PushSDP string `json:"push_sdp"`
	PT      int    `json:"pt"`
	Input   []struct {
		Seq     uint16 `json:"seq"`
		TS      uint32 `json:"ts"`
		Marker  bool   `json:"marker"`
		Payload string `json:"payload"`
	} `json:"input"`
	Status int `json:"flv_status"`
	Output []struct {
		Type int    `json:"type"`
		Data string `json:"data"`
	} `json:"output"`
}

// loadDepGolden 读取一个金样文件。
func loadDepGolden(t *testing.T, name string) depGolden {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(depGoldenDir, name+".json"))
	if err != nil {
		t.Fatalf("读取金样失败: %v", err)
	}
	var g depGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

// inputPackets 把金样里的输入还原成 Packet，序号保持金样里的原值（丢包的缺口保留）。
func (g depGolden) inputPackets(t *testing.T, clock uint32) []*Packet {
	t.Helper()
	var out []*Packet
	for _, in := range g.Input {
		payload, err := hex.DecodeString(in.Payload)
		if err != nil {
			t.Fatal(err)
		}
		data := make([]byte, tcpHeaderSize+headerSize+len(payload))
		h := data[tcpHeaderSize:]
		h[0] = rtpVersionByte
		h[1] = byte(g.PT)
		if in.Marker {
			h[1] |= markBit
		}
		binary.BigEndian.PutUint16(h[2:], in.Seq)
		binary.BigEndian.PutUint32(h[4:], in.TS)
		binary.BigEndian.PutUint32(h[8:], testSSRC)
		copy(h[headerSize:], payload)
		out = append(out, &Packet{Data: data, SampleRate: clock, NtpStamp: uint64(in.TS) * msPerSecond / uint64(clock)})
	}
	return out
}

// wantTags 取金样里指定类型的标签数据，跳过序列头标签（AAC 的 af00、H.264 的 1700、H.265 的 90）。
func (g depGolden) wantTags(typ int) [][]byte {
	var out [][]byte
	for _, o := range g.Output {
		d, err := hex.DecodeString(o.Data)
		if err != nil || o.Type != typ || len(d) < 2 {
			continue
		}
		if typ == flvTypeAudio && d[0] == flvAACRawHeader[0] && d[1] == 0 || typ == flvTypeVideo && (d[0] == 0x17 && d[1] == 0 || d[0] == 0x90) {
			continue
		}
		out = append(out, d)
	}
	return out
}

// audioTags 把音频包解包，每个帧做成一个 FLV 标签数据。
func audioTags(name string, pkts []*Packet) [][]byte {
	var out [][]byte
	if strings.HasPrefix(name, "aac") {
		dec := NewAACDecoder()
		for _, p := range pkts {
			for _, f := range dec.Input(p) {
				if f.Payload()[0] != depSacrificeByte {
					out = append(out, append([]byte(flvAACRawHeader), f.Payload()...))
				}
			}
		}
		return out
	}
	dec := NewCommonDecoder(media.CodecG711A)
	for _, p := range pkts {
		for _, f := range dec.Input(p) {
			if f.Payload()[0] != depSacrificeByte {
				out = append(out, append([]byte{flvG711AHeader}, f.Payload()...))
			}
		}
	}
	return out
}

// videoTags 把视频包解包成帧，再按官方版 FLV 封装的规则做成标签数据：
// 配置帧（SPS、PPS、VPS）并入后面第一个非配置帧；时间戳相同的帧合成一个标签，每个 NAL 前加 4 字节长度；
// 最后一个标签要等到下一帧到来才会发出，所以不输出。标签里的 cts 取 0（它来自到达时间，不在比对范围内）。
// 允许超长：解包、合帧、补参数集是一条顺序流程，闭包共用状态，拆开要传很多参数
func videoTags(name string, pkts []*Packet) [][]byte {
	isH265 := strings.HasPrefix(name, "h265")
	var frames []media.Frame
	d264, d265 := NewH264Decoder(), NewH265Decoder()
	for _, p := range pkts {
		if isH265 {
			fs, _ := d265.Input(p) // 尽力清理：本测试只比对帧数据，不关心 gopStart
			frames = append(frames, fs...)
		} else {
			fs, _ := d264.Input(p) // 尽力清理：本测试只比对帧数据，不关心 gopStart
			frames = append(frames, fs...)
		}
	}
	var tags [][]byte
	var cur []byte
	var curPTS uint64
	var key, open, hasConfig bool
	var config []byte // 最近一次见到的参数集（带长度前缀），关键帧前没有参数集时补上
	flush := func() {
		if open {
			if key && !hasConfig {
				cur = append(slices.Clone(config), cur...)
			}
			tags = append(tags, videoTagHeader(isH265, key, cur))
		}
		cur, key, open, hasConfig = nil, false, false, false
	}
	for _, f := range frames {
		if open && !f.IsConfig() && f.PTS != curPTS {
			flush()
		}
		if !f.IsConfig() {
			curPTS, open = f.PTS, true
		}
		key = key || f.IsKey() || f.IsConfig()
		nal := binary.BigEndian.AppendUint32(nil, uint32(len(f.Payload())))
		nal = append(nal, f.Payload()...)
		cur = append(cur, nal...)
		if f.IsConfig() {
			config = append(slices.Clone(config), nal...)
			hasConfig = true
		}
	}
	return tags // 最后一个未发出的标签不输出
}

// videoTagHeader 给一个标签的 NAL 数据加上 FLV 视频标签头（cts 为 0）。
func videoTagHeader(isH265, key bool, nals []byte) []byte {
	if isH265 {
		flag := byte(0x91)
		if !key {
			flag = 0xa1
		}
		return append([]byte{flag, 'h', 'v', 'c', '1', 0, 0, 0}, nals...)
	}
	flag := byte(flvInterAVC)
	if key {
		flag = flvKeyAVC
	}
	return append([]byte{flag, 1, 0, 0, 0}, nals...)
}

// stripCTS 去掉标签头里的 cts 字段（视频标签头里第 2 到 4 字节，H.265 是第 5 到 7 字节），其余原样比较。
func stripCTS(name string, tag []byte) []byte {
	if strings.HasPrefix(name, "aac") || strings.HasPrefix(name, "g711") {
		return tag
	}
	hdr := flvAVCHeaderLen
	cts := 2
	if strings.HasPrefix(name, "h265") {
		hdr, cts = flvHEVCHeaderLen, 5
	}
	if len(tag) < hdr {
		return tag
	}
	out := bytes.Clone(tag)
	clear(out[cts : cts+3])
	return out
}

// depDeferred 是金样已录制、但结果取决于解包之后的轨道层（AAC 轨道对 ADTS 头的处理）的用例：
// 本包只做解包，等实现 AAC 轨道的卡实现后再比对。
var depDeferred = map[string]string{
	"aac_adts_in_payload": "官方版 AAC 轨道按 ADTS 头里的帧长再分帧，帧长对不上的整帧丢弃，属于轨道层",
}

// TestDepacketizeGolden 把推给官方版的畸形输入（丢包、坏长度、不支持的类型等）交给本包的解包器，
// 再按官方版 FLV 封装的规则做成标签，必须和官方版 HTTP-FLV 输出的标签数据完全一致。
// 不比较标签时间戳和 cts：没有 RTCP SR 时官方版用包到达时间算时间戳，不在解包逻辑里。
// 官方版回 404（流一直没有出现）的用例没有标签可比，由后面实现 FLV 输出的卡覆盖。
// 允许超长：表驱动覆盖全部畸形输入金样
func TestDepacketizeGolden(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(depGoldenDir, "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("没有找到金样: %v", err)
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		t.Run(name, func(t *testing.T) {
			if why, ok := depDeferred[name]; ok {
				t.Skipf("待封装层实现后比对: %s", why)
			}
			g := loadDepGolden(t, name)
			if g.Status != 200 {
				t.Skipf("官方版 HTTP-FLV 状态码 %d，没有标签可比", g.Status)
			}
			clock := uint32(90000)
			if strings.HasPrefix(name, "aac") || strings.HasPrefix(name, "g711") {
				clock = 8000
			}
			pkts := g.inputPackets(t, clock)
			var got [][]byte
			var want [][]byte
			if strings.HasPrefix(name, "h26") {
				got, want = videoTags(name, pkts), g.wantTags(flvTypeVideo)
			} else {
				got, want = audioTags(name, pkts), g.wantTags(flvTypeAudio)
			}
			compareTags(t, name, got, want)
		})
	}
}

// compareTags 逐个标签比较数据（视频忽略 cts）。
func compareTags(t *testing.T, name string, got, want [][]byte) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("标签数不同: 得到 %d，金样 %d", len(got), len(want))
	}
	for i := range want {
		if !bytes.Equal(stripCTS(name, got[i]), stripCTS(name, want[i])) {
			t.Fatalf("第 %d 个标签不同:\n得到 %x\n金样 %x", i, got[i], want[i])
		}
	}
}
