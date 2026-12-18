package rtmp

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// collected 是解析器交出来的一条消息的摘要，测试里用它和期望值比较。
type collected struct {
	typ    uint8
	stream uint32
	stamp  uint32
	chunk  uint32
	body   []byte
}

// parsed 是一次解析的结果：收齐的全部消息和消耗的字节数。
type parsed struct {
	msgs []collected
	used int
}

// parseAll 把 data 一次性交给解析器，返回收齐的全部消息和消耗的字节数。
func parseAll(t *testing.T, p *chunkParser, data []byte) parsed {
	t.Helper()
	var out parsed
	n, err := p.parse(data, func(m *message) error {
		out.msgs = append(out.msgs, collected{m.typ, m.stream, m.timestamp, m.chunkID, bytes.Clone(m.body)})
		return nil
	})
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	out.used = n
	return out
}

// mustAppend 把一条消息切块追加到 dst 后面，出错就让用例失败。
func mustAppend(t *testing.T, dst []byte, m w.Msg, csid, chunkSize int) []byte {
	t.Helper()
	out, _, err := appendMessage(dst, m.Type, m.Stream, m.Payload, m.Timestamp, csid, chunkSize)
	if err != nil {
		t.Fatalf("切块失败: %v", err)
	}
	return out
}

// TestAppendMessageRoundTrip 各种负载长度、块大小和时间戳（含扩展时间戳）下，切块再解析能还原出同一条消息。
func TestAppendMessageRoundTrip(t *testing.T) {
	for _, size := range []int{1, 127, 128, 129, 300, 70000} {
		for _, chunk := range []int{1, 128, 4096, serverChunkSize} {
			if size/chunk > 2000 {
				continue
			}
			for _, stamp := range []uint32{0, 100, extendedStamp - 1, extendedStamp, extendedStamp + 5, 1 << 31} {
				t.Run(fmt.Sprintf("size=%d chunk=%d stamp=%d", size, chunk, stamp), func(t *testing.T) {
					payload := bytes.Repeat([]byte{0xAB, 0xCD, 0x01}, size)[:size]
					wire, total, err := appendMessage(nil, TypeVideo, 1, payload, stamp, chunkVideo, chunk)
					if err != nil || total != len(wire) {
						t.Fatalf("切块: total=%d len=%d err=%v", total, len(wire), err)
					}
					p := newChunkParser()
					p.chunkSizeIn = int64(chunk)
					res := parseAll(t, p, wire)
					got, n := res.msgs, res.used
					want := collected{TypeVideo, 1, stamp, chunkVideo, payload}
					if len(got) != 1 || n != len(wire) || !bytes.Equal(got[0].body, want.body) ||
						got[0].typ != want.typ || got[0].stream != want.stream || got[0].stamp != want.stamp {
						t.Errorf("还原不一致: 收到 %d 条，消耗 %d/%d", len(got), n, len(wire))
					}
				})
			}
		}
	}
}

// TestAppendMessageRejectsBadChunkStream 服务端发送只用一字节的基本块头，块流 ID 超出 2 到 63 就报错。
func TestAppendMessageRejectsBadChunkStream(t *testing.T) {
	for _, csid := range []int{-1, 0, 1, 64, 1000} {
		if _, _, err := appendMessage(nil, TypeCmd, 0, []byte{1}, 0, csid, 128); err == nil {
			t.Errorf("块流 ID %d 应该报错", csid)
		}
	}
}

// TestAppendMessageEmptyPayload 空消息只发一个块头，没有消息体，也不发扩展时间戳之后的数据块。
func TestAppendMessageEmptyPayload(t *testing.T) {
	wire, total, err := appendMessage(nil, TypeData, 1, nil, 7, chunkRequestAfter, 128)
	if err != nil || total != 12 || len(wire) != 12 {
		t.Fatalf("空消息应该只有 12 字节的块头: %d, %d, %v", total, len(wire), err)
	}
	res := parseAll(t, newChunkParser(), wire)
	got, n := res.msgs, res.used
	if len(got) != 0 || n != 12 {
		t.Errorf("空消息不应该交付: 收到 %d 条，消耗 %d", len(got), n)
	}
}

// TestChunkParserByteByByte 数据一个字节一个字节地到达，结果和一次性给完全相同：
// 每次数据不够时解析器不消耗任何字节，状态更新是幂等的。
func TestChunkParserByteByByte(t *testing.T) {
	var wire []byte
	wire = mustAppend(t, wire, w.Msg{Type: TypeAudio, Stream: 1, Timestamp: extendedStamp + 9, Payload: bytes.Repeat([]byte{7}, 300)}, chunkAudio, 128)
	wire = mustAppend(t, wire, w.Msg{Type: TypeCmd, Timestamp: 5, Payload: []byte("hello")}, chunkRequestBefore, 128)
	whole := parseAll(t, newChunkParser(), wire).msgs

	p := newChunkParser()
	var got []collected
	var pending []byte
	for _, b := range wire {
		pending = append(pending, b)
		n, err := p.parse(pending, func(m *message) error {
			got = append(got, collected{m.typ, m.stream, m.timestamp, m.chunkID, bytes.Clone(m.body)})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		pending = pending[n:]
	}
	if len(pending) != 0 || fmt.Sprint(got) != fmt.Sprint(whole) || len(got) != 2 {
		t.Errorf("逐字节结果和一次性不一致: 剩余 %d，逐字节 %d 条，一次性 %d 条", len(pending), len(got), len(whole))
	}
}

// TestChunkParserHeaderFormats 块头格式 0、1、2、3 依次出现：格式 1、2 的时间戳是差值，格式 3 沿用上一条的差值，
// 消息类型、长度、消息流 ID 也沿用。
func TestChunkParserHeaderFormats(t *testing.T) {
	body := []byte{1, 2, 3, 4}
	wire := w.Cat(
		w.Fmt0Header(5, 1000, 4, TypeAudio, 1), body,
		w.Fmt1Header(5, 20, 4, TypeAudio), body,
		w.Fmt2Header(5, 30), body,
		w.Fmt3Header(5, false, 0), body,
	)
	res := parseAll(t, newChunkParser(), wire)
	got, n := res.msgs, res.used
	if n != len(wire) || len(got) != 4 {
		t.Fatalf("应该收齐 4 条，实际 %d 条，消耗 %d/%d", len(got), n, len(wire))
	}
	for i, wantStamp := range []uint32{1000, 1020, 1050, 1080} {
		if got[i].stamp != wantStamp || got[i].stream != 1 || got[i].typ != TypeAudio || got[i].chunk != 5 {
			t.Errorf("第 %d 条: %+v，期望时间戳 %d", i, got[i], wantStamp)
		}
	}
}

// TestChunkParserLongChunkStreamIDs 块流 ID 的两种扩展写法：64 到 319 用 1 个扩展字节，64 到 65599 用 2 个。
func TestChunkParserLongChunkStreamIDs(t *testing.T) {
	for _, csid := range []uint32{64, 100, 319, 320, 1000, 65599} {
		wire := w.Cat(w.Fmt0Header(csid, 1, 2, TypeData, 0), []byte{9, 9})
		got := parseAll(t, newChunkParser(), wire).msgs
		if len(got) != 1 || got[0].chunk != csid {
			t.Errorf("块流 ID %d 解析成了 %+v", csid, got)
		}
	}
}

// TestBasicHeaderNeedsMoreBytes 基本块头的扩展字节不够时报告“需要更多数据”。
func TestBasicHeaderNeedsMoreBytes(t *testing.T) {
	if _, _, _, ok := basicHeader([]byte{0x00}); ok {
		t.Error("一个字节的 csid=0 形式不完整")
	}
	if _, _, _, ok := basicHeader([]byte{0x01, 0x00}); ok {
		t.Error("两个字节的 csid=1 形式不完整")
	}
	if f, c, ext, ok := basicHeader([]byte{0x43}); !ok || f != 1 || c != 3 || ext != 0 {
		t.Errorf("普通基本块头解析错误: %d %d %d %v", f, c, ext, ok)
	}
}

// TestChunkParserRejectsShrinkingBody 同一块流上一条消息还没收齐时，新的块头把长度改小到比已收到的还小，解析器报错（会话据此断开）。
func TestChunkParserRejectsShrinkingBody(t *testing.T) {
	wire := w.Cat(w.Fmt0Header(4, 0, 10, TypeData, 0), []byte{1, 2, 3, 4, 5}, w.Fmt1Header(4, 0, 2, TypeData), []byte{6})
	p := newChunkParser()
	p.chunkSizeIn = 5
	_, err := p.parse(wire, func(*message) error { return nil })
	if !errors.Is(err, errBadBodySize) {
		t.Errorf("错误 = %v，期望 errBadBodySize", err)
	}
}

// TestChunkParserDispatchError 回调返回错误时解析立即停止，错误原样返回。
func TestChunkParserDispatchError(t *testing.T) {
	boom := errors.New("boom")
	wire := w.Cat(w.Fmt0Header(4, 0, 1, TypeData, 0), []byte{1}, w.Fmt0Header(4, 0, 1, TypeData, 0), []byte{2})
	calls := 0
	_, err := newChunkParser().parse(wire, func(*message) error { calls++; return boom })
	if !errors.Is(err, boom) || calls != 1 {
		t.Errorf("calls=%d err=%v", calls, err)
	}
}

// TestChunkParserZeroChunkSize 对端把块大小设成 0 时不会报错也不会死循环：每个块最多带 0 字节，
// 解析器因为凑不齐数据而停下，等待更多输入（官方版同样不校验块大小）。
func TestChunkParserZeroChunkSize(t *testing.T) {
	p := newChunkParser()
	p.chunkSizeIn = 0
	wire := w.Cat(w.Fmt0Header(4, 0, 3, TypeData, 0), []byte{1, 2, 3})
	res := parseAll(t, p, wire)
	got, n := res.msgs, res.used
	if len(got) != 0 || n != 12 {
		t.Errorf("块大小为 0 时应该只消耗块头: 收到 %d 条，消耗 %d", len(got), n)
	}
}
