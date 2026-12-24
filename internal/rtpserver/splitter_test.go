package rtpserver

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
)

// 门禁用例 test_rtp_session_bounds 的改写：断言恢复搜索不会返回缓冲区之前的位置，
// 伪匹配被拒绝，正常帧仍能恢复。

// putU32 在 buf 的 off 处写大端 32 位数。
func putU32(buf []byte, off int, v uint32) { binary.BigEndian.PutUint32(buf[off:], v) }

// putPSFlag 在 buf 的 off 处写 PS 系统头标志 00 00 01 BB。
func putPSFlag(buf []byte, off int) { copy(buf[off:], []byte{0, 0, 1, 0xbb}) }

// writeFramed 在 off 处写一帧 [2 字节长度][12 字节 RTP 头][负载]，SSRC 在 off+10。
func writeFramed(buf []byte, off int, ssrc uint32, rtpLen uint16) {
	binary.BigEndian.PutUint16(buf[off:], rtpLen)
	buf[off+2], buf[off+3], buf[off+5] = 0x80, 96, 1
	putU32(buf, off+10, ssrc)
}

// TestFindSSRCRewindSafety 第一个 SSRC 必须从 min_offset 起搜，跳过头部的伪匹配。
func TestFindSSRCRewindSafety(t *testing.T) {
	const ssrc = 0x11223344
	buf := make([]byte, 64)
	putU32(buf, 2, ssrc)
	putU32(buf, 12, ssrc)
	if got := findSSRC(buf, ssrc, 10); got != 12 {
		t.Fatalf("min_offset=10 应跳过早期匹配：%d", got)
	}
	if got := findSSRC(buf, ssrc, 2); got != 2 {
		t.Fatalf("min_offset=2 保持旧行为：%d", got)
	}
	if got := findSSRC(make([]byte, 64), 0, 10); got != 10 {
		t.Fatalf("SSRC 为 0 时也要遵守最小偏移：%d", got)
	}
	tiny := make([]byte, 12)
	putU32(tiny, 2, ssrc)
	if got := findSSRC(tiny, ssrc, 10); got != -1 {
		t.Fatalf("缓冲区比最小偏移还短不能匹配：%d", got)
	}
}

// TestFindPSHeaderFlagRewindSafety PS 系统头标志必须从 min_offset 起搜。
func TestFindPSHeaderFlagRewindSafety(t *testing.T) {
	buf := make([]byte, 80)
	putPSFlag(buf, 2)
	putPSFlag(buf, 40)
	if got := findPSHeaderFlag(buf, 34); got != 40 {
		t.Fatalf("min_offset=34：%d", got)
	}
	if got := findPSHeaderFlag(buf, 2); got != 2 {
		t.Fatalf("min_offset=2：%d", got)
	}
	only := make([]byte, 64)
	putPSFlag(only, 2)
	if got := findPSHeaderFlag(only, 34); got != -1 {
		t.Fatalf("只有早期伪匹配时必须失败：%d", got)
	}
}

// TestSearchBySSRCRejectsHeadMatch 缓冲区前部的 SSRC 伪匹配必须被拒绝，并且不改搜索状态。
func TestSearchBySSRCRejectsHeadMatch(t *testing.T) {
	const ssrc = 0x11223344
	buf := make([]byte, 64)
	putU32(buf, 2, ssrc)
	putU32(buf, 6, ssrc)
	st := searchState{searching: true}
	if got := searchBySSRC(buf, ssrc, &st); got != -1 {
		t.Fatalf("应拒绝：%d", got)
	}
	if st.finished || !st.searching {
		t.Fatalf("失败时不能改状态：%+v", st)
	}
}

// TestSearchBySSRCLegitRecovery 两个完整的带长度帧：返回第一帧起点并结束搜索。
func TestSearchBySSRCLegitRecovery(t *testing.T) {
	const ssrc = 0x11223344
	buf := make([]byte, 64)
	writeFramed(buf, 0, ssrc, 30)
	writeFramed(buf, 32, ssrc, 30)
	st := searchState{searching: true}
	if got := searchBySSRC(buf, ssrc, &st); got != 0 {
		t.Fatalf("应返回第一帧起点：%d", got)
	}
	if !st.finished || st.searching {
		t.Fatalf("起点在 0 时应结束搜索：%+v", st)
	}
}

// TestSearchBySSRCLengthMismatch 第一个 SSRC 不是真包头（间隔和长度对不上）时，从第二个 SSRC 所在包继续。
func TestSearchBySSRCLengthMismatch(t *testing.T) {
	const ssrc = 0x11223344
	buf := make([]byte, 96)
	writeFramed(buf, 0, ssrc, 30)
	writeFramed(buf, 40, ssrc, 30) // 间隔 40 不等于 30+2
	st := searchState{searching: true}
	if got := searchBySSRC(buf, ssrc, &st); got != 40 {
		t.Fatalf("应回退到第二个包的起点：%d", got)
	}
	if st.finished {
		t.Fatal("没有确认恢复，不应标记 finished")
	}
}

// TestSearchBySSRCLengthBeyondBuffer 长度字段超过剩余数据时判定数据不够。
func TestSearchBySSRCLengthBeyondBuffer(t *testing.T) {
	const ssrc = 0x11223344
	buf := make([]byte, 40)
	writeFramed(buf, 0, ssrc, 500)
	st := searchState{searching: true}
	if got := searchBySSRC(buf, ssrc, &st); got != -1 {
		t.Fatalf("应返回数据不够：%d", got)
	}
}

// TestSearchByPSHeaderFlagRejectsHeadMatch 头部的 PS 标志伪匹配被拒绝，不覆盖 SSRC，不改状态。
func TestSearchByPSHeaderFlagRejectsHeadMatch(t *testing.T) {
	buf := make([]byte, 64)
	putPSFlag(buf, 2)
	ssrc := uint32(0xDEADBEEF)
	st := searchState{searching: true}
	if got := searchByPSHeaderFlag(buf, &ssrc, &st); got != -1 {
		t.Fatalf("应拒绝：%d", got)
	}
	if ssrc != 0xDEADBEEF || st.finished || !st.searching {
		t.Fatalf("失败时不能改 ssrc 和状态：%x %+v", ssrc, st)
	}
}

// TestSearchByPSHeaderFlagLegitRecovery 标志正好在 34：回退得到帧起点，取出 SSRC，结束搜索。
func TestSearchByPSHeaderFlagLegitRecovery(t *testing.T) {
	const want = 0x11223344
	buf := make([]byte, 64)
	writeFramed(buf, 0, want, 30)
	putPSFlag(buf, 34)
	var ssrc uint32
	st := searchState{searching: true}
	if got := searchByPSHeaderFlag(buf, &ssrc, &st); got != 0 {
		t.Fatalf("应返回帧起点：%d", got)
	}
	if !st.finished || st.searching || ssrc != want {
		t.Fatalf("状态或 SSRC 不对：%+v %x", st, ssrc)
	}
}

// collect 创建分帧器并收集每个交出来的包（拷贝，因为回调里的切片只在回调期间有效）。
func collect(t *testing.T) (*splitter, *[][]byte) {
	t.Helper()
	var got [][]byte
	return newSplitter(func(p []byte) { got = append(got, bytes.Clone(p)) }), &got
}

// newBareSplitter 创建一个丢弃所有包的分包器，只用来测试错误路径。
func newBareSplitter() *splitter {
	return newSplitter(func([]byte) {})
}

// lenPacket 生成带 2 字节长度前缀的包。
func lenPacket(body []byte) []byte {
	return append([]byte{byte(len(body) >> 8), byte(len(body))}, body...)
}

// TestSplitterLengthPrefixed 一次输入里多个包、半个包留到下一次，字节逐个输入也能切对。
func TestSplitterLengthPrefixed(t *testing.T) {
	a, b := bytes.Repeat([]byte{1}, 20), bytes.Repeat([]byte{2}, 33)
	stream := append(lenPacket(a), lenPacket(b)...)
	s, got := collect(t)
	if err := s.input(stream[:25]); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 || !bytes.Equal((*got)[0], a) {
		t.Fatalf("第一次应只切出第一个包：%d", len(*got))
	}
	if err := s.input(stream[25:]); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 2 || !bytes.Equal((*got)[1], b) {
		t.Fatal("第二个包不对")
	}
	s2, got2 := collect(t)
	for i := range stream {
		if err := s2.input(stream[i : i+1]); err != nil {
			t.Fatal(err)
		}
	}
	if len(*got2) != 2 || !bytes.Equal((*got2)[0], a) || !bytes.Equal((*got2)[1], b) {
		t.Fatal("逐字节输入结果不对")
	}
}

// TestSplitterInterleaved RTSP 交织格式：'$'、通道号、2 字节长度；格式一旦判定不是交织就不再检查。
func TestSplitterInterleaved(t *testing.T) {
	body := bytes.Repeat([]byte{7}, 16)
	pkt := append([]byte{'$', 0}, lenPacket(body)...)
	s, got := collect(t)
	if err := s.input(append(pkt, pkt...)); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 2 || !bytes.Equal((*got)[0], body) {
		t.Fatalf("交织格式应切出 2 个包：%d", len(*got))
	}
	if err := s.input(lenPacket(body)); err != nil || len(*got) != 3 {
		t.Fatalf("交织格式后接普通格式：%v %d", err, len(*got))
	}
	if s.isInterleaved {
		t.Fatal("遇到非 '$' 开头后应停止交织判断")
	}
}

// TestSplitterEhome 海康 ehome：256 字节私有头，之后是长度前缀的包；包头第 13 字节是 '\r' 时整体后移。
func TestSplitterEhome(t *testing.T) {
	rtp := bytes.Repeat([]byte{9}, 40)
	hdr := make([]byte, ehomeOffset+4)
	hdr[0], hdr[1], hdr[2] = 0x01, 0x00, 0x01
	binary.BigEndian.PutUint16(hdr[ehomeOffset+2:], uint16(len(rtp)))
	s, got := collect(t)
	if err := s.input(append(hdr, rtp...)); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 || !bytes.Equal((*got)[0], rtp) || !s.isEhome {
		t.Fatalf("ehome 解析不对：%d %v", len(*got), s.isEhome)
	}
	crlf := bytes.Clone(rtp)
	crlf[12] = '\r'
	hdr2 := bytes.Clone(hdr)
	binary.BigEndian.PutUint16(hdr2[ehomeOffset+2:], uint16(len(crlf)))
	s2, got2 := collect(t)
	if err := s2.input(append(hdr2, crlf...)); err != nil {
		t.Fatal(err)
	}
	want := append([]byte{}, crlf[:12]...)
	want = append(want, crlf[13:]...)
	if len(*got2) != 1 || len((*got2)[0]) != len(crlf)-1 || !bytes.Equal((*got2)[0], want) {
		t.Fatalf("第 13 字节是 \\r 时应吃掉它：%v", (*got2))
	}
}

// TestSplitterCacheLimit 残留数据超过上限时清空并报错。
func TestSplitterCacheLimit(t *testing.T) {
	s := newBareSplitter()
	s.buf = make([]byte, maxCacheSize+1)
	if err := s.input([]byte{0}); !errors.Is(err, errCacheTooBig) {
		t.Fatalf("应报缓存过大：%v", err)
	}
	if len(s.buf) != 0 {
		t.Fatal("报错后缓存应清空")
	}
}

// TestSplitterBadTail 上层给出越界的包尾位置时报分包逻辑异常。
func TestSplitterBadTail(t *testing.T) {
	s := newBareSplitter()
	s.searchTail = func(data []byte) (int, bool) { return len(data) + 1, true }
	if err := s.input([]byte{1, 2, 3, 4}); !errors.Is(err, errSplitLogic) {
		t.Fatalf("应报分包逻辑异常：%v", err)
	}
}

// TestSplitterIngestReadBufferEquivalence 比较原64KiB与新16KiB读取边界；
// 帧大小超过新读取缓冲、普通/交织/ehome包等均不截断。
// 允许超长：同一组分片数据交替不同读块验证完整顺序和字节。
func TestSplitterIngestReadBufferEquivalence(t *testing.T) {
	a, b, c := bytes.Repeat([]byte{7}, 1300), bytes.Repeat([]byte{8}, 50000), bytes.Repeat([]byte{9}, 22000)
	for _, mode := range []string{"length", "interleaved", "ehome"} {
		t.Run(mode, func(t *testing.T) {
			var stream []byte
			for _, body := range [][]byte{a, b, c} {
				switch mode {
				case "length":
					stream = append(stream, lenPacket(body)...)
				case "interleaved":
					stream = append(stream, '$', 0)
					stream = append(stream, lenPacket(body)...)
				case "ehome":
					hdr := make([]byte, ehomeOffset+4)
					hdr[0], hdr[1], hdr[2] = 1, 0, 1
					binary.BigEndian.PutUint16(hdr[ehomeOffset+2:], uint16(len(body)))
					stream = append(stream, hdr...)
					stream = append(stream, body...)
				}
			}
			replay := func(readSize int) [][]byte {
				s, got := collect(t)
				for off := 0; off < len(stream); off += readSize {
					if err := s.input(bytes.Clone(stream[off:min(off+readSize, len(stream))])); err != nil {
						t.Fatal(err)
					}
				}
				return *got
			}
			large, small := replay(readBufSize), replay(ingestReadBufSize)
			if len(large) != 3 || len(small) != 3 {
				t.Fatalf("分帧数旧%d 新%d", len(large), len(small))
			}
			for i, want := range [][]byte{a, b, c} {
				if !bytes.Equal(large[i], want) || !bytes.Equal(small[i], want) {
					t.Fatalf("大包截断/错位%d", i)
				}
			}
		})
	}
}
