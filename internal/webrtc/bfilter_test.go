package webrtc

import (
	"testing"

	pionrtp "github.com/pion/rtp"
)

// bitsToBytes 把 "1010" 这样的位串补零对齐成字节，用来手工拼 slice 头。
func bitsToBytes(bits string) []byte {
	out := make([]byte, (len(bits)+7)/8)
	for i, c := range bits {
		if c == '1' {
			out[i/8] |= 0x80 >> (i % 8)
		}
	}
	return out
}

// 各种 slice 头：first_mb_in_slice=0（位 1）后接 slice_type 的指数哥伦布码。
var (
	sliceP  = bitsToBytes("1" + "1")     // slice_type=0
	sliceBh = bitsToBytes("1" + "010")   // slice_type=1
	sliceI  = bitsToBytes("1" + "011")   // slice_type=2
	sliceB6 = bitsToBytes("1" + "00111") // slice_type=6
	slice5  = bitsToBytes("1" + "00110") // slice_type=5（P1）
	slice9  = bitsToBytes("1" + "0001010")
	slice10 = bitsToBytes("1" + "0001011") // 超过 9 的非法值
)

// nal 拼一个带 NAL 头的单包负载。
func nal(typ byte, body []byte) []byte {
	return append([]byte{0x60 | typ}, body...)
}

// stapA 把若干 NAL 拼成 STAP-A 负载。
func stapA(nals ...[]byte) []byte {
	out := []byte{0x78}
	for _, n := range nals {
		out = append(out, byte(len(n)>>8), byte(len(n)))
		out = append(out, n...)
	}
	return out
}

// fuA 拼 FU-A 负载。
func fuA(start bool, typ byte, body []byte) []byte {
	h := typ
	if start {
		h |= 0x80
	}
	return append([]byte{0x7c, h}, body...)
}

// TestBFilter_single 覆盖单包：只有非 IDR 与三种数据分区里的 B 片会被识别。
func TestBFilter_single(t *testing.T) {
	cases := []struct {
		name    string
		payload []byte
		want    bool
	}{
		{"B 片", nal(1, sliceBh), true},
		{"整帧 B 片", nal(1, sliceB6), true},
		{"数据分区 A 的 B 片", nal(2, sliceBh), true},
		{"数据分区 C 的 B 片", nal(4, sliceBh), true},
		{"P 片", nal(1, sliceP), false},
		{"I 片", nal(1, sliceI), false},
		{"slice_type 5", nal(1, slice5), false},
		{"slice_type 9", nal(1, slice9), false},
		{"slice_type 10 非法", nal(1, slice10), false},
		{"IDR 不看 slice_type", nal(5, sliceBh), false},
		{"SEI", nal(6, sliceBh), false},
		{"SPS", nal(7, []byte{0x42, 0x00}), false},
		{"类型 25-27", []byte{0x79, 0xa0}, false},
		{"类型 29-31", []byte{0x7f, 0xa0}, false},
		{"空负载", nil, false},
		{"只有 NAL 头", []byte{0x61}, false},
		{"slice 头全零", nal(1, []byte{0x00}), false},
		{"前导零超过 30 位", nal(1, []byte{0, 0, 0, 0, 0}), false},
	}
	for _, c := range cases {
		if got := isBFramePacket(c.payload); got != c.want {
			t.Errorf("%s: 得到 %v 期望 %v", c.name, got, c.want)
		}
	}
}

// TestBFilter_stapA 聚合包里任何一个 NAL 是 B 片就整包丢弃，长度字段异常则放行。
func TestBFilter_stapA(t *testing.T) {
	sps := nal(7, []byte{0x42, 0x00, 0x1f})
	pps := nal(8, []byte{0xce, 0x3c})
	cases := []struct {
		name    string
		payload []byte
		want    bool
	}{
		{"参数集加 B 片", stapA(sps, pps, nal(1, sliceBh)), true},
		{"B 片在前", stapA(nal(1, sliceB6), sps), true},
		{"全是 P 片", stapA(sps, nal(1, sliceP)), false},
		{"只有参数集", stapA(sps, pps), false},
		{"长度越界放行", append(stapA(sps), 0x00, 0x20, 0x61, 0xa0), false},
		{"长度为零放行", append(stapA(sps), 0x00, 0x00, 0x61, 0xa0), false},
		{"越界前已有 B 片", append(stapA(nal(1, sliceBh)), 0x00, 0x20), true},
		{"只有类型字节", []byte{0x78}, false},
		{"长度字段被截断", []byte{0x78, 0x00}, false},
		{"嵌套的 FU-A 不识别", stapA([]byte{0x7c, 0x81, 0xa0}), false},
	}
	for _, c := range cases {
		if got := isBFramePacket(c.payload); got != c.want {
			t.Errorf("%s: 得到 %v 期望 %v", c.name, got, c.want)
		}
	}
}

// TestBFilter_fua 只看 FU-A 起始片：B 片起始片被丢，后续片照常放行。
func TestBFilter_fua(t *testing.T) {
	if !isBFramePacket(fuA(true, 1, sliceBh)) {
		t.Error("B 片起始片应被丢弃")
	}
	if isBFramePacket(fuA(false, 1, sliceBh)) {
		t.Error("后续片不含 slice 头，不应被丢弃")
	}
	if isBFramePacket(fuA(true, 5, sliceBh)) {
		t.Error("IDR 起始片不应被丢弃")
	}
	if isBFramePacket(fuA(true, 1, sliceP)) {
		t.Error("P 片起始片不应被丢弃")
	}
}

// TestBFilter_fuaShort 覆盖 FU-A 过短或没有 slice 数据的边界。
func TestBFilter_fuaShort(t *testing.T) {
	for name, payload := range map[string][]byte{
		"只有类型字节":   {0x7c},
		"没有 slice": {0x7c, 0x81},
	} {
		if isBFramePacket(payload) {
			t.Errorf("%s 不应被丢弃", name)
		}
	}
}

// TestBFilter_truncated 覆盖指数哥伦布编码被截断：缺失的位按 0 补，结果仍按官方版取值。
func TestBFilter_truncated(t *testing.T) {
	var pos int
	if got := expGolomb(nil, &pos); got != -1 {
		t.Errorf("空数据应返回 -1，得到 %d", got)
	}
	pos = 0
	if got := expGolomb([]byte{0x10}, &pos); got != 7 {
		// 0001 0000：3 个前导零，之后读 3 位 000，结果 7。
		t.Errorf("0x10 应得 7，得到 %d", got)
	}
	// 0000 0001 后没有后续位：前导零 7 个，数据位全缺，值为 127。
	pos = 0
	if got := expGolomb([]byte{0x01}, &pos); got != 127 {
		t.Errorf("截断时应得 127，得到 %d", got)
	}
	// 全零：读到末尾仍没有 1，值为 (1<<8)-1。
	pos = 0
	if got := expGolomb([]byte{0x00}, &pos); got != 255 {
		t.Errorf("全零应得 255，得到 %d", got)
	}
}

// rtpPkt 构造一个只带序号、时间戳和负载的 RTP 包。
func rtpPkt(seq uint16, ts uint32, payload []byte) *pionrtp.Packet {
	return &pionrtp.Packet{Header: pionrtp.Header{Version: 2, SequenceNumber: seq, Timestamp: ts}, Payload: payload}
}

// TestBFilter_reseq 序号重写：领先首包不超过 4 时原样，超过后从首包序号加一逐包重写（含与前面重号的官方怪癖）。
func TestBFilter_reseq(t *testing.T) {
	f := &bFrameFilter{}
	p := nal(1, sliceP)
	var got []uint16
	for seq := uint16(100); seq <= 108; seq++ {
		pkt := rtpPkt(seq, 1000, p)
		if !f.process(pkt) {
			t.Fatalf("seq %d 不应被丢弃", seq)
		}
		got = append(got, pkt.SequenceNumber)
	}
	want := []uint16{100, 101, 102, 103, 104, 101, 102, 103, 104}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("序号重写结果 %v 期望 %v", got, want)
		}
	}
}

// TestBFilter_reseqSkipB 被丢的 B 包不改变后续包的原始序号，序号差由重写按官方规则处理。
func TestBFilter_reseqSkipB(t *testing.T) {
	f := &bFrameFilter{}
	if !f.process(rtpPkt(10, 100, nal(1, sliceP))) {
		t.Fatal("首包不应被丢弃")
	}
	if f.process(rtpPkt(11, 200, nal(1, sliceBh))) {
		t.Fatal("B 片应被丢弃")
	}
	pkt := rtpPkt(12, 300, nal(1, sliceP))
	if !f.process(pkt) || pkt.SequenceNumber != 12 {
		t.Fatalf("领先 2 不重写，得到 %d", pkt.SequenceNumber)
	}
}

// TestBFilter_stampRegression 时间戳比已发出的小就丢弃，相等放行。
func TestBFilter_stampRegression(t *testing.T) {
	f := &bFrameFilter{}
	p := nal(1, sliceP)
	if !f.process(rtpPkt(1, 5000, p)) {
		t.Fatal("首包应放行")
	}
	if f.process(rtpPkt(2, 4999, p)) {
		t.Error("时间戳回退应丢弃")
	}
	if !f.process(rtpPkt(3, 5000, p)) {
		t.Error("时间戳相等应放行")
	}
	if !f.process(rtpPkt(4, 6000, p)) {
		t.Error("时间戳前进应放行")
	}
	if f.process(rtpPkt(5, 5500, p)) {
		t.Error("回退到已发出的时间戳之前应丢弃")
	}
}

// TestBFilter_firstPacketB 首包是 B 片时被丢弃且不初始化基准，基准取第一个放行的包。
func TestBFilter_firstPacketB(t *testing.T) {
	f := &bFrameFilter{}
	if f.process(rtpPkt(1, 100, nal(1, sliceBh))) {
		t.Fatal("B 片应丢弃")
	}
	pkt := rtpPkt(50, 50, nal(1, sliceP))
	if !f.process(pkt) || pkt.SequenceNumber != 50 {
		t.Fatalf("基准应取首个放行包，得到 %d", pkt.SequenceNumber)
	}
}

// TestBFilter_wrap 序号在 16 位边界回绕：官方版按整数比较，回绕后不再重写，这里照旧。
func TestBFilter_wrap(t *testing.T) {
	f := &bFrameFilter{}
	p := nal(1, sliceP)
	f.process(rtpPkt(65534, 1, p))
	pkt := rtpPkt(2, 2, p)
	if !f.process(pkt) || pkt.SequenceNumber != 2 {
		t.Fatalf("回绕后应保持原序号，得到 %d", pkt.SequenceNumber)
	}
}

// TestBFilter_emptyPayload 空负载包放行。
func TestBFilter_emptyPayload(t *testing.T) {
	f := &bFrameFilter{}
	if !f.process(rtpPkt(1, 1, nil)) {
		t.Fatal("空负载应放行")
	}
}
