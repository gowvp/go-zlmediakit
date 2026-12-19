package rtmpwire

import (
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestAMFBuildersDecode 每个 AMF 构造函数编出来的字节都能被独立的解码器还原成预期的值，
// 编码和解码各自按规范写，互相印证。
func TestAMFBuildersDecode(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
		want any
	}{
		{"数字", Num(1.5), 1.5},
		{"布尔", Bool(true), true},
		{"字符串", Str("abc"), "abc"},
		{"长字符串", LongStr("long"), "long"},
		{"null", Null(), nil},
		{"undefined", Undef(), Undefined{}},
		{"对象", Obj(P("a", Num(1)), P("b", Str("x"))), map[string]any{"a": 1.0, "b": "x"}},
		{"重复键保留第一个", Obj(P("a", Num(1)), P("a", Num(2))), map[string]any{"a": 1.0}},
		{"ECMA 数组带个数", ECMA(P("k", Null())), map[string]any{"k": nil, ecmaCountKey: 1.0}},
		{"ECMA 个数可以乱写", ECMACount(9, P("k", Null())), map[string]any{"k": nil, ecmaCountKey: 9.0}},
		{"严格数组", Strict(Num(1), Str("z")), []any{1.0, "z"}},
		{"空严格数组", Strict(), []any{}},
		{"非 UTF-8 字符串写成十六进制", []byte{MarkerString, 0, 2, 0xff, 0xfe}, "<hex:fffe>"},
		{"NaN 写成文字", Num(nan()), "<NaN>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Decode(tc.in)
			if len(got) != 1 || !reflect.DeepEqual(got[0], tc.want) {
				t.Errorf("得到 %#v，期望 %#v", got, tc.want)
			}
		})
	}
}

// nan 返回一个 NaN。
func nan() float64 {
	var zero float64
	return zero / zero
}

// TestAMFDecodeProblems 数据不对时解码器把问题写成一条描述文字返回，而不是 panic，这样差异能直接在金样里看到。
func TestAMFDecodeProblems(t *testing.T) {
	cases := map[string][]byte{
		"数字不完整":     Num(1)[:4],
		"布尔不完整":     {MarkerBoolean},
		"字符串不完整":    {MarkerString, 0},
		"字符串内容太短":   {MarkerString, 0, 5, 'a'},
		"日期不认识":     Date(1, 0),
		"引用不认识":     Ref(1),
		"对象缺结束标记":   {MarkerObject, 0, 1, 'k', MarkerNull},
		"对象键太长":     {MarkerObject, 0, 9, 'k'},
		"对象值解不出":    {MarkerObject, 0, 1, 'k', MarkerReference},
		"对象缺键长":     {MarkerObject, 0},
		"ECMA 数据不够": {MarkerECMAArray, 0},
		"严格数组缺个数":   {MarkerStrictArray, 0},
		"严格数组元素不够":  StrictCount(2, Num(1)),
		"嵌套太深":      NestedObjects(maxDecodeDepth + 5),
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			got := Decode(in)
			last, ok := got[len(got)-1].(string)
			if !ok || !strings.HasPrefix(last, "<解码失败") {
				t.Errorf("应该以解码失败描述结尾，实际 %#v", got)
			}
		})
	}
	if got := Decode(nil); len(got) != 0 {
		t.Errorf("空输入应该没有值: %#v", got)
	}
}

// nestDepth 数一个解码结果的嵌套层数：沿着键 k 或 x（对象）或第一个元素（数组）一路往里走。
func nestDepth(v any) int {
	n := 0
	for {
		switch x := v.(type) {
		case map[string]any:
			n++
			next, ok := x["k"]
			if !ok {
				next, ok = x["x"]
			}
			if !ok {
				return n
			}
			v = next
		case []any:
			n++
			if len(x) == 0 {
				return n
			}
			v = x[0]
		default:
			return n
		}
	}
}

// TestNestedBuilders 嵌套构造函数生成的层数和 NestedX（上游 test_amf 的形状）都和声明一致。
func TestNestedBuilders(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   []byte
		want int
	}{
		{"对象", NestedObjects(5), 5}, {"ECMA", NestedECMA(5), 5}, {"严格数组", NestedStrict(5), 5},
		{"X 对象", NestedX("object", 7), 7}, {"X ECMA", NestedX("ecma", 7), 7}, {"X 严格数组", NestedX("strict", 7), 7},
	} {
		got := Decode(tc.in)
		if len(got) != 1 || nestDepth(got[0]) != tc.want {
			t.Errorf("%s: 解出 %#v，期望 %d 层", tc.name, got, tc.want)
		}
	}
}

// TestAMF3StringAndU29 AMF3 字符串的长度按标准 U29 编码：各个边界值编码后能被标准解码还原。
func TestAMF3StringAndU29(t *testing.T) {
	decode := func(b []byte) (uint32, int) {
		var v uint32
		for i := range 4 {
			c := b[i]
			if i == 3 {
				return v<<8 | uint32(c), 4
			}
			v = v<<7 | uint32(c&0x7f)
			if c&0x80 == 0 {
				return v, i + 1
			}
		}
		return v, 4
	}
	for _, v := range []uint32{0, 1, 127, 128, 16383, 16384, 2097151, 2097152, 1 << 28, 1<<29 - 1} {
		enc := u29(v)
		if got, n := decode(enc); got != v || n != len(enc) {
			t.Errorf("u29(%d) = % x，解码得到 %d（%d 字节）", v, enc, got, n)
		}
	}
	s := AMF3Str(strings.Repeat("a", 200))
	if s[0] != 0x06 || len(s) != 1+2+200 {
		t.Errorf("AMF3Str 长字符串头部不对: % x", s[:4])
	}
}

// TestChunkHeaderBytes 各种块头的精确字节：基本头的三种长度、fmt0 到 fmt3 的长度，扩展时间戳追加 4 字节。
func TestChunkHeaderBytes(t *testing.T) {
	for _, tc := range []struct {
		fmtBits byte
		csid    uint32
		want    []byte
	}{
		{0, 3, []byte{0x03}},
		{3, 63, []byte{0xFF}},
		{0, 64, []byte{0x00, 0x00}},
		{1, 319, []byte{0x40, 0xFF}},
		{0, 320, []byte{0x01, 0x00, 0x01}},
		{2, 65599, []byte{0x81, 0xFF, 0xFF}},
	} {
		if got := BasicHeader(tc.fmtBits, tc.csid); !bytes.Equal(got, tc.want) {
			t.Errorf("BasicHeader(%d, %d) = % x，期望 % x", tc.fmtBits, tc.csid, got, tc.want)
		}
	}
	lens := map[string]int{
		"fmt0":     len(Fmt0Header(3, 1, 2, TypeCmd, 1)),
		"fmt0 扩展":  len(Fmt0Header(3, extTimestampMarker, 2, TypeCmd, 1)),
		"fmt1":     len(Fmt1Header(3, 1, 2, TypeCmd)),
		"fmt1 扩展":  len(Fmt1Header(3, extTimestampMarker, 2, TypeCmd)),
		"fmt2":     len(Fmt2Header(3, 1)),
		"fmt2 扩展":  len(Fmt2Header(3, extTimestampMarker)),
		"fmt3":     len(Fmt3Header(3, false, 0)),
		"fmt3 扩展":  len(Fmt3Header(3, true, 7)),
		"fmt0 长ID": len(Fmt0Header(1000, 1, 2, TypeCmd, 1)),
	}
	want := map[string]int{"fmt0": 12, "fmt0 扩展": 16, "fmt1": 8, "fmt1 扩展": 12, "fmt2": 4, "fmt2 扩展": 8, "fmt3": 1, "fmt3 扩展": 5, "fmt0 长ID": 14}
	if !reflect.DeepEqual(lens, want) {
		t.Errorf("块头长度 = %v，期望 %v", lens, want)
	}
	h := Fmt0Header(3, 0x010203, 0x0a0b0c, TypeAudio, 0x01020304)
	if !bytes.Equal(h, []byte{0x03, 0x01, 0x02, 0x03, 0x0a, 0x0b, 0x0c, TypeAudio, 0x04, 0x03, 0x02, 0x01}) {
		t.Errorf("fmt0 字段字节序不对: % x", h)
	}
}

// feedInPieces 把 data 按 piece 字节一份喂给读取器，返回收齐的全部消息。
func feedInPieces(r *chunkReader, data []byte, piece int) []Message {
	var out []Message
	for len(data) > 0 {
		n := min(piece, len(data))
		out = append(out, r.Feed(data[:n])...)
		data = data[n:]
	}
	return out
}

// TestChunksRoundTrip 各种负载长度、块大小、时间戳（含扩展）和块流 ID 下，切块再由读取器还原得到同一条消息，
// 数据怎么分段到达都一样。
func TestChunksRoundTrip(t *testing.T) {
	for _, size := range []int{0, 1, 127, 128, 129, 1000} {
		for _, chunk := range []int{1, 128, 4096} {
			for _, ts := range []uint32{0, 99, extTimestampMarker - 1, extTimestampMarker, 1 << 30} {
				for _, csid := range []uint32{3, 63, 64, 320} {
					payload := bytes.Repeat([]byte{0x5a, 0xa5}, size)[:size]
					m := Msg{Type: TypeVideo, Stream: 1, Timestamp: ts, Payload: payload}
					for _, piece := range []int{1, 7, 1 << 20} {
						r := newChunkReader()
						r.chunkSize = chunk
						got := feedInPieces(r, Chunks(m, csid, chunk), piece)
						if len(got) != 1 || got[0].CSID != csid || got[0].Type != TypeVideo || got[0].Stream != 1 ||
							got[0].TS != ts || !bytes.Equal(got[0].Payload, payload) || r.Pending() != 0 {
							t.Fatalf("size=%d chunk=%d ts=%d csid=%d piece=%d: 还原不一致 %+v", size, chunk, ts, csid, piece, got)
						}
					}
				}
			}
		}
	}
}

// TestChunkReaderFollowsSetChunkSize 读取器收到服务端的 Set Chunk Size 之后，用新的块大小解析后面的消息。
func TestChunkReaderFollowsSetChunkSize(t *testing.T) {
	r := newChunkReader()
	wire := Chunks(Msg{Type: TypeSetChunkSize, Payload: be32(1000)}, 2, DefaultChunkSize)
	wire = append(wire, Chunks(Msg{Type: TypeAudio, Stream: 1, Payload: bytes.Repeat([]byte{1}, 900)}, 6, 1000)...)
	got := r.Feed(wire)
	if len(got) != 2 || len(got[1].Payload) != 900 || r.chunkSize != 1000 {
		t.Errorf("收到 %d 条，块大小 %d", len(got), r.chunkSize)
	}
}

// TestChunkReaderHeaderFormats 块头格式 0、1、2、3 依次出现：格式 1、2 的时间戳是增量，格式 3 沿用上一次的增量。
func TestChunkReaderHeaderFormats(t *testing.T) {
	body := []byte{1, 2, 3, 4}
	wire := Cat(
		Fmt0Header(5, 1000, 4, TypeAudio, 1), body,
		Fmt1Header(5, 20, 4, TypeAudio), body,
		Fmt2Header(5, 30), body,
		Fmt3Header(5, false, 0), body,
	)
	got := newChunkReader().Feed(wire)
	if len(got) != 4 {
		t.Fatalf("收到 %d 条", len(got))
	}
	for i, want := range []uint32{1000, 1020, 1050, 1080} {
		if got[i].TS != want || got[i].Stream != 1 || got[i].Type != TypeAudio {
			t.Errorf("第 %d 条 = %+v，期望时间戳 %d", i, got[i], want)
		}
	}
}

// TestChunkReaderWaitsForMoreData 数据不够一个块时不消耗任何字节，也不改变状态，补齐之后一次解出。
func TestChunkReaderWaitsForMoreData(t *testing.T) {
	r := newChunkReader()
	wire := Chunks(Msg{Type: TypeData, Payload: []byte("hello")}, 4, DefaultChunkSize)
	for cut := 1; cut < len(wire); cut++ {
		r = newChunkReader()
		if got := r.Feed(wire[:cut]); len(got) != 0 || r.Pending() != cut {
			t.Fatalf("前 %d 字节不应该解出消息: %d 条，剩余 %d", cut, len(got), r.Pending())
		}
		if got := r.Feed(wire[cut:]); len(got) != 1 || string(got[0].Payload) != "hello" {
			t.Fatalf("补齐后应该解出消息: %+v", got)
		}
	}
	if _, _, _, ok := parseBasic([]byte{0x00}); ok {
		t.Error("两字节形式的基本头只有一个字节时应该报数据不够")
	}
	if _, _, _, ok := parseBasic([]byte{0x01, 0x00}); ok {
		t.Error("三字节形式的基本头只有两个字节时应该报数据不够")
	}
}

// TestHandshakeBuilders 握手构造函数：内容确定、长度对、复杂握手 C1 的摘要自洽、坏摘要确实不对。
func TestHandshakeBuilders(t *testing.T) {
	simple := SimpleC1()
	if len(simple) != HandshakeSize || !bytes.Equal(simple[:8], make([]byte, 8)) || !bytes.Equal(simple, SimpleC1()) {
		t.Error("简单握手 C1 应该长 1536、前 8 字节为零且内容确定")
	}
	for schema := range 2 {
		for _, offset := range []int{0, 1, 3, 4, 100, 727} {
			c1 := ComplexC1(schema, offset)
			pos := digestPos(c1, schema)
			if len(c1) != HandshakeSize || string(c1[4:8]) != complexVersion ||
				!bytes.Equal(c1[pos:pos+digestSize], hmacSHA256(fpKey[:fpKeyPrefix], cutDigest(c1, pos))) {
				t.Errorf("schema=%d offset=%d: 复杂握手 C1 不自洽", schema, offset)
			}
		}
	}
	bad := BadDigestC1()
	for schema := range 2 {
		pos := digestPos(bad, schema)
		if bytes.Equal(bad[pos:pos+digestSize], hmacSHA256(fpKey[:fpKeyPrefix], cutDigest(bad, pos))) {
			t.Errorf("坏摘要 C1 在 schema%d 下摘要居然是对的", schema)
		}
	}
}

// fakeServerHandshake 按规范独立拼一份服务端应答，用来检验 InspectHandshake：complex 为真时带 S1 摘要和 S2 摘要。
func fakeServerHandshake(c1 []byte, complexSchema int) []byte {
	s1, s2 := filler(HandshakeSize, 0x44), filler(HandshakeSize, 0x55)
	copy(s1[:8], make([]byte, 8))
	if complexSchema >= 0 {
		copy(s1[4:8], []byte{4, 5, 0, 1})
		pos := digestPos(s1, complexSchema)
		copy(s1[pos:], hmacSHA256(fmsKey[:fmsKeyPrefix], cutDigest(s1, pos)))
		cpos := digestPos(c1, complexSchema)
		key := hmacSHA256(fmsKey, c1[cpos:cpos+digestSize])
		copy(s2[HandshakeSize-digestSize:], hmacSHA256(key, s2[:HandshakeSize-digestSize]))
	} else {
		s2 = c1
	}
	return Cat([]byte{3}, s1, s2)
}

// TestInspectHandshake 对简单握手和两种布局的复杂握手应答，InspectHandshake 给出正确的结论。
func TestInspectHandshake(t *testing.T) {
	simple := SimpleC1()
	info := InspectHandshake(fakeServerHandshake(simple, -1), simple)
	if info.S0 != 3 || info.S1Schema != -1 || !info.S2EchoesC1 || info.S2DigestValid || info.S1VersionHex != "00000000" {
		t.Errorf("简单握手: %+v", info)
	}
	for schema := range 2 {
		c1 := ComplexC1(schema, 10)
		info := InspectHandshake(fakeServerHandshake(c1, schema), c1)
		if info.S1Schema != schema || !info.S2DigestValid || info.S2EchoesC1 || info.S1VersionHex != "04050001" {
			t.Errorf("schema%d: %+v", schema, info)
		}
	}
	bad := BadDigestC1()
	if info := InspectHandshake(fakeServerHandshake(bad, -1), bad); info.S2DigestValid {
		t.Errorf("坏摘要的 S2 摘要不应该有效: %+v", info)
	}
	if !inAlphabet([]byte("simple")) || inAlphabet([]byte("SIMPLE")) {
		t.Error("字符表判断不对")
	}
}

// TestMediaSamples 内置的媒体样本：头字节、可识别的长度，元数据能被解出。
func TestMediaSamples(t *testing.T) {
	if c := H264Config(); c[0] != videoKeyHead || c[1] != 0 || len(c) < 30 {
		t.Errorf("H264Config 头 % x", c[:2])
	}
	if k := H264Key(); k[0] != videoKeyHead || k[1] != 1 {
		t.Errorf("H264Key 头 % x", k[:2])
	}
	if p := H264Inter(); p[0] != videoInterHead || p[1] != 1 {
		t.Errorf("H264Inter 头 % x", p[:2])
	}
	if c := AACConfig(); c[0] != audioAACHead || c[1] != 0 || len(c) != 4 {
		t.Errorf("AACConfig = % x", c)
	}
	if f := AACFrame(); f[0] != audioAACHead || f[1] != 1 {
		t.Errorf("AACFrame 头 % x", f[:2])
	}
	meta := Decode(Metadata())
	if len(meta) != 1 || meta[0].(map[string]any)["width"] != 64.0 {
		t.Errorf("Metadata 解出 %#v", meta)
	}
	defer func() {
		if recover() == nil {
			t.Error("非法的十六进制常量应该 panic")
		}
	}()
	mustHex("zz")
}

// TestCommandBuilders 命令构造函数的内容：命令名、事务 ID 和参数的顺序。
func TestCommandBuilders(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
		want []any
	}{
		{"connect", ConnectCmd("live"), []any{"connect", 1.0, map[string]any{"app": "live", "tcUrl": "rtmp://127.0.0.1/live"}}},
		{"createStream", CreateStreamCmd(2), []any{"createStream", 2.0, nil}},
		{"publish", PublishCmd(3, "s", "live"), []any{"publish", 3.0, nil, "s", "live"}},
		{"play", PlayCmd(4, "s"), []any{"play", 4.0, nil, "s", -2.0}},
		{"deleteStream", DeleteStreamCmd(5, 1), []any{"deleteStream", 5.0, nil, 1.0}},
		{"setDataFrame", SetDataFrame(Null()), []any{"@setDataFrame", "onMetaData", nil}},
	}
	for _, tc := range cases {
		if got := Decode(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: 得到 %#v，期望 %#v", tc.name, got, tc.want)
		}
	}
	if StreamName("a", 3) != "a_3" {
		t.Error("StreamName 不对")
	}
}

// TestMatchers 消息匹配函数：命令名、状态码、任意 onStatus。
func TestMatchers(t *testing.T) {
	status := Message{Type: TypeCmd, Payload: Command("onStatus", 0, Null(), Obj(P("code", Str("NetStream.Play.Start"))))}
	other := Message{Type: TypeCmd, Payload: Command("_result", 1, Null())}
	data := Message{Type: TypeData, Payload: Command("onStatus", 0, Null())}
	if !IsCmd("onStatus")(status) || IsCmd("onStatus")(other) || IsCmd("onStatus")(data) {
		t.Error("IsCmd 判断不对")
	}
	if !IsStatus("NetStream.Play.Start")(status) || IsStatus("x")(status) || IsStatus("x")(other) || IsStatus("x")(data) {
		t.Error("IsStatus 判断不对")
	}
	if !IsAnyStatus(status) || IsAnyStatus(other) {
		t.Error("IsAnyStatus 判断不对")
	}
	short := Message{Type: TypeCmd, Payload: Command("onStatus", 0)}
	if IsStatus("x")(short) {
		t.Error("没有状态对象的 onStatus 不应该匹配任何状态码")
	}
}

// scriptServer 起一个只接一条连接的本机服务：按简单握手应答并读完 C2，然后把连接交给 script。返回地址。
func scriptServer(t *testing.T, script func(c net.Conn)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }() // 尽力清理：测试连接
		c1 := make([]byte, 1+HandshakeSize)
		if _, err := io.ReadFull(c, c1); err != nil {
			return
		}
		if _, err := c.Write(fakeServerHandshake(c1[1:], -1)); err != nil {
			return
		}
		if _, err := io.ReadFull(c, make([]byte, HandshakeSize)); err != nil {
			return
		}
		script(c)
	}()
	t.Cleanup(func() {
		_ = ln.Close() // 尽力清理：测试监听
		<-done
	})
	return ln.Addr().String()
}

// onStatusMsg 返回一条 onStatus 消息切好块的字节。
func onStatusMsg(code string) []byte {
	return Chunks(Msg{Type: TypeCmd, Stream: 1, Payload: Command("onStatus", 0, Null(), Obj(P("code", Str(code))))}, 5, DefaultChunkSize)
}

// newGate 返回一个放行信号：脚本服务端在 wait 上等，测试在合适的时机调用 open（可以重复调用）。
// 测试函数里要用 defer open()，保证无论成败脚本协程都不会一直等下去。
func newGate() (wait <-chan struct{}, open func()) {
	ch := make(chan struct{})
	var once sync.Once
	return ch, func() { once.Do(func() { close(ch) }) }
}

// TestSessionDrainAndResult 会话的收发：握手检查、按阶段整理服务端消息、状态码记录、断开检测和结果文档。
func TestSessionDrainAndResult(t *testing.T) {
	wait, open := newGate()
	defer open()
	addr := scriptServer(t, func(c net.Conn) {
		_, _ = c.Write(onStatusMsg("X.One")) // 尽力清理：测试服务端，写失败说明客户端已经走了
		<-wait
		_, _ = c.Write(onStatusMsg("X.Two")) // 尽力清理：同上
	})
	s, err := Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.HandshakeSimple()
	s.Drain("first", Quiet(300*time.Millisecond), MaxWait(3*time.Second))
	open()
	s.Drain("end", UntilClosed(), MaxWait(3*time.Second))
	if s.Err() != nil {
		t.Fatal(s.Err())
	}
	res := s.Result()
	phases := res["phases"].([]map[string]any)
	if len(phases) != 2 || res["closed"] != true || !s.Closed() || res["handshake"] == nil {
		t.Fatalf("结果文档不对: %#v", res)
	}
	for i, ph := range phases {
		if got := len(ph["messages"].([]any)); got != 1 {
			t.Errorf("第 %d 阶段应该有 1 条消息，实际 %d", i+1, got)
		}
	}
	if !s.Saw("X.One") || !s.Saw("X.Two") || s.Saw("X.Three") {
		t.Error("状态码记录不对")
	}
	if phases[0]["wire_sha256"] == nil || phases[0]["wire_bytes"].(int) == 0 {
		t.Error("阶段应该记录线上字节数和摘要")
	}
}

// TestSessionStopAfterAndSummary StopAfter 在满足条件的消息之后很快结束；Summary 模式只数个数。
func TestSessionStopAfterAndSummary(t *testing.T) {
	wait, open := newGate()
	defer open()
	addr := scriptServer(t, func(c net.Conn) {
		for range 3 {
			_, _ = c.Write(onStatusMsg("X.Many")) // 尽力清理：测试服务端
		}
		_, _ = c.Write(Chunks(Msg{Type: TypeAck, Payload: be32(5)}, 2, DefaultChunkSize)) // 尽力清理：同上
		<-wait                                                                            // 一直保持连接，直到测试结束，这样 Drain 只能靠 StopAfter 结束
	})
	s, err := Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.HandshakeSimple()
	start := time.Now()
	s.Drain("sum", Summary(), StopAfter(IsStatus("X.Many")), MaxWait(5*time.Second))
	if time.Since(start) > 3*time.Second || s.Closed() {
		t.Errorf("StopAfter 应该在命中后很快结束（连接还开着）: closed=%v", s.Closed())
	}
	ph := s.Result()["phases"].([]map[string]any)[0]
	counts := ph["counts"].(map[string]int)
	if counts["type20:onStatus"] != 3 || len(ph["messages"].([]any)) != 1 {
		t.Errorf("摘要模式: counts=%v messages=%v", counts, ph["messages"])
	}
}

// readClientMessages 在服务端连接上读客户端发来的消息，直到收齐 n 条（读取器自己会在收到 Set Chunk Size 之后改用新的块大小）。
func readClientMessages(c net.Conn, n int) []Message {
	r := newChunkReader()
	var msgs []Message
	buf := make([]byte, 4096)
	for len(msgs) < n {
		k, err := c.Read(buf)
		if err != nil {
			return msgs
		}
		msgs = append(msgs, r.Feed(buf[:k])...)
	}
	return msgs
}

// TestSessionSends 客户端发出的字节：命令、块大小、用户控制消息都能被读取器还原，Set Chunk Size 之后改用新块大小，块大小被限制在合理范围内。
func TestSessionSends(t *testing.T) {
	got := make(chan []Message, 1)
	addr := scriptServer(t, func(c net.Conn) { got <- readClientMessages(c, 4) })
	s, err := Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.HandshakeSimple()
	s.SendCmd(0, CreateStreamCmd(2))
	s.SetChunkSize(300)
	s.UserControl(EventSetBuffer, []byte{0, 0, 0, 1, 0, 0, 0, 100})
	s.Send(Msg{Type: TypeAudio, Stream: 1, Payload: bytes.Repeat([]byte{1}, 290)}, 6)
	var msgs []Message
	select {
	case msgs = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("服务端没有收齐消息")
	}
	if len(msgs) != 4 || msgs[0].Type != TypeCmd || msgs[1].Type != TypeSetChunkSize || msgs[2].Type != TypeUserControl ||
		msgs[3].Type != TypeAudio || len(msgs[3].Payload) != 290 {
		t.Errorf("收到的消息不对: %+v", msgs)
	}
	if s.Err() != nil {
		t.Error(s.Err())
	}
	s.SetChunkSize(0)
	s.SetChunkSize(1 << 30)
	if s.chunkSize != maxSendChunkSize {
		t.Errorf("块大小应该被限制在 %d，实际 %d", maxSendChunkSize, s.chunkSize)
	}
}

// stubConn 是写入永远失败的连接，读取返回 readErr：用来模拟“服务端已经断开”（io.EOF）和“写不出去但服务端没断开”（读超时）。
type stubConn struct {
	net.Conn
	readErr error
}

// Read 总是返回预设的错误。
func (c stubConn) Read([]byte) (int, error) { return 0, c.readErr }

// Write 总是失败。
func (stubConn) Write([]byte) (int, error) { return 0, errors.New("写失败") }

// SetReadDeadline 什么都不做。
func (stubConn) SetReadDeadline(time.Time) error { return nil }

// SetWriteDeadline 什么都不做。
func (stubConn) SetWriteDeadline(time.Time) error { return nil }

// timeoutError 是一个读超时错误。
type timeoutError struct{}

// Error 返回错误文字。
func (timeoutError) Error() string { return "i/o timeout" }

// Timeout 表示这是超时。
func (timeoutError) Timeout() bool { return true }

// Temporary 表示可以重试。
func (timeoutError) Temporary() bool { return true }

// TestSessionWriteErrorHandling 写入错误先记下，由下一次 Drain 判断：服务端确实断开了就当预期内；没断开才让用例失败。
func TestSessionWriteErrorHandling(t *testing.T) {
	newSession := func(readErr error) *Session {
		return &Session{conn: stubConn{readErr: readErr}, rd: newChunkReader(), chunkSize: DefaultChunkSize}
	}

	s := newSession(io.EOF)
	s.Write([]byte("x"))
	if s.Err() != nil {
		t.Fatal("写入错误不应该立刻让用例失败")
	}
	s.Drain("after_close", Quiet(50*time.Millisecond))
	if s.Err() != nil || !s.Closed() {
		t.Errorf("服务端已断开时写入错误是预期内的: err=%v closed=%v", s.Err(), s.Closed())
	}

	s2 := newSession(timeoutError{})
	s2.Write([]byte("x"))
	s2.Drain("still_open", Quiet(30*time.Millisecond), MaxWait(100*time.Millisecond))
	if s2.Err() == nil || s2.Closed() {
		t.Errorf("服务端没断开时写入错误必须让用例失败: err=%v closed=%v", s2.Err(), s2.Closed())
	}
	s2.Write([]byte("more"))
	s2.Drain("after_error")
	if len(s2.phases) != 1 {
		t.Error("出错之后的操作都应该被跳过")
	}
}

// TestSessionHandshakeEdges 服务端在握手阶段就断开时记成 handshake_aborted，并且没有握手信息；连不上的地址返回错误。
func TestSessionHandshakeEdges(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }() // 尽力清理：测试监听
	go func() {
		if c, err := ln.Accept(); err == nil {
			_ = c.Close() // 尽力清理：模拟服务端一收到连接就断开
		}
	}()
	s, err := Dial(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.HandshakeSimple()
	s.Drain("after")
	if s.Err() != nil || !s.Closed() || len(s.phases) == 0 || s.phases[0]["name"] != "handshake_aborted" {
		t.Fatalf("err=%v closed=%v phases=%v", s.Err(), s.Closed(), s.phases)
	}
	s.SkipC2()
	s.SendC2()
	if s.hsDone || s.Result()["handshake"] != nil {
		t.Error("没有收到 S1 时不应该认为握手完成")
	}
	if _, err := Dial("127.0.0.1:1"); err == nil {
		t.Error("连不上的地址应该返回错误")
	}
}

// startTLSSink 起一个 TLS 监听（证书用标准库测试服务的自签名证书）：每条连接读 4 个字节，读到就通过返回的通道交出来；
// 监听在测试结束时关闭。返回监听地址。
func startTLSSink(t *testing.T) (string, <-chan []byte) {
	t.Helper()
	cert := httptest.NewUnstartedServer(http.NotFoundHandler())
	cert.StartTLS()
	t.Cleanup(cert.Close)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", cert.TLS)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() }) // 尽力清理：测试监听
	got := make(chan []byte, 1)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }() // 尽力清理：测试连接
				buf := make([]byte, 4)
				if _, err := io.ReadFull(c, buf); err == nil {
					got <- buf
				}
			}()
		}
	}()
	return ln.Addr().String(), got
}

// TestDialTLS DialTLS 先完成 TLS 握手再交给会话：写出去的字节服务端按原样收到；
// 证书不被信任时返回错误；连不上的地址返回错误。
func TestDialTLS(t *testing.T) {
	addr, got := startTLSSink(t)
	s, err := DialTLS(addr, &tls.Config{InsecureSkipVerify: true}) //nolint:gosec // 测试用自签名证书
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Write([]byte("rtmp"))
	select {
	case b := <-got:
		if string(b) != "rtmp" {
			t.Errorf("服务端收到 %q", b)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("服务端没有收到 TLS 连接上写出的字节")
	}
	if _, err := DialTLS(addr, nil); err == nil {
		t.Error("自签名证书不被信任时应该返回错误")
	}
	if _, err := DialTLS("127.0.0.1:1", nil); err == nil {
		t.Error("连不上的地址应该返回错误")
	}
}

// TestEnvClosesAllSessions Env 开的连接结束时统一关闭。
func TestEnvClosesAllSessions(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }() // 尽力清理：测试监听
	e := &Env{Addr: ln.Addr().String()}
	for range 2 {
		if _, err := e.Dial(); err != nil {
			t.Fatal(err)
		}
	}
	e.Close()
	if len(e.sessions) != 2 {
		t.Errorf("sessions = %d", len(e.sessions))
	}
	if _, err := (&Env{Addr: "127.0.0.1:1"}).Dial(); err == nil {
		t.Error("连不上应该返回错误")
	}
}

// TestDescribe 各类服务端消息整理进金样的字段：控制消息的数值、用户控制事件、命令的 AMF、媒体的头与摘要、未知类型的十六进制。
func TestDescribe(t *testing.T) {
	cases := []struct {
		name string
		m    Message
		key  string
		want any
	}{
		{"块大小", Message{Type: TypeSetChunkSize, Payload: be32(60000)}, "value", int64(60000)},
		{"对端带宽", Message{Type: TypePeerBW, Payload: append(be32(5000000), 2)}, "limit_type", int64(2)},
		{"用户控制", Message{Type: TypeUserControl, Payload: []byte{0, 6, 1, 2, 3, 4}}, "data_hex", "01020304"},
		{"消息过短", Message{Type: TypeAck, Payload: []byte{1}}, "value", int64(-1)},
		{"命令", Message{Type: TypeCmd, Payload: Str("x")}, "amf", []any{"x"}},
		{"视频", Message{Type: TypeVideo, Payload: []byte{1, 2}}, "head_hex", "0102"},
		{"未知类型", Message{Type: 99, Payload: []byte{0xab}}, "hex", "ab"},
	}
	for _, tc := range cases {
		if got := describe(tc.m)[tc.key]; !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %s = %#v，期望 %#v", tc.name, tc.key, got, tc.want)
		}
	}
	if got := hexTail([]byte{1}, 1) + "|" + hexTail([]byte{1, 2}, 1); got != "|02" {
		t.Errorf("hexTail = %q", got)
	}
}
