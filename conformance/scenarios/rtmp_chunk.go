package scenarios

import (
	"strings"

	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// 分块用例里反复用到的固定取值。
const (
	// padLen 是“占位命令”里填充字符串的长度：命令总长超过默认块大小 128，会被切成多块。
	padLen = 400

	// smallChunk 是用例里把块大小调小之后用的值，能让一条 25 字节的命令被切成 3 块。
	smallChunk = 10

	// bigChunkSize 是“把块大小调到很大”用例里设置的值，比后面两个消息体都大，保证整条消息只有一块。
	bigChunkSize = 8 << 20

	// okBodyLen 是服务端能收下的单块大小：不超过官方版 4 MiB 的解析缓存上限。
	okBodyLen = 3 << 20

	// tooBigBodyLen 是超过 4 MiB 解析缓存上限的单块大小：官方版会因为缓存过大断开连接。
	tooBigBodyLen = 6 << 20
)

// afterHandshakeOnly 完成简单握手后执行 fn；不发 connect，省掉每个用例里一模一样的 5 条回复，
// 因为 createStream 之类的命令在没有 connect 的连接上同样会被处理。
func afterHandshakeOnly(name string, fn func(s *rtmpwire.Session)) rtmpCase {
	return single(name, func(s *rtmpwire.Session) {
		s.HandshakeSimple()
		fn(s)
	})
}

// probe 发一条 createStream 并把回复记成名为 probe 的阶段：用来确认前面发的奇怪字节没有把连接带偏。
func probe(s *rtmpwire.Session, txid float64) {
	s.SendCmd(0, rtmpwire.CreateStreamCmd(txid))
	s.Drain("probe")
}

// csMsg 返回一条 createStream 命令消息。
func csMsg(txid float64, stream uint32) rtmpwire.Msg {
	return rtmpwire.Msg{Type: rtmpwire.TypeCmd, Stream: stream, Payload: rtmpwire.CreateStreamCmd(txid)}
}

// pad 返回一条未知命令：服务端不认识它，既不回复也不断开，但它的字节必须被正确吃掉。
func pad() []byte {
	return rtmpwire.Command("pad", 0, rtmpwire.Str(strings.Repeat("x", padLen)))
}

// splitWrites 把 b 按 sizes 给出的长度依次分次写出，最后一次写出剩余部分。
func splitWrites(s *rtmpwire.Session, b []byte, sizes ...int) {
	for _, n := range sizes {
		s.Write(b[:n])
		b = b[n:]
	}
	s.Write(b)
}

// chunkCases 覆盖块头四种格式、各种块流 ID 写法、扩展时间戳、块大小变化、交错、
// 没有上下文的头、消息长度异常和字节分段到达。
func chunkCases() []rtmpCase {
	out := chunkBasics()
	out = append(out, chunkContexts()...)
	out = append(out, chunkSizes()...)
	out = append(out, chunkAbnormal()...)
	out = append(out, chunkLimits()...)
	return append(out, chunkSplits()...)
}

// chunkBasics 是多块拼接、块流 ID 各种长度、消息流 ID 和扩展时间戳的用例。
// 允许超长：这是用例清单，每一项是一个独立的用例，没有共用逻辑，拆开只会让同类用例分散。
func chunkBasics() []rtmpCase {
	csidCase := func(name string, csid uint32) rtmpCase {
		return afterHandshakeOnly(name, func(s *rtmpwire.Session) {
			s.Send(csMsg(2, 0), csid)
			s.Drain("createStream")
		})
	}
	tsCase := func(name string, ts uint32, chunk int) rtmpCase {
		return afterHandshakeOnly(name, func(s *rtmpwire.Session) {
			s.SetChunkSize(uint32(chunk))
			m := csMsg(2, 0)
			m.Timestamp = ts
			s.Send(m, 3)
			probe(s, 3)
		})
	}
	return []rtmpCase{
		afterHandshakeOnly("CK/multi_chunk_default_128", func(s *rtmpwire.Session) { s.SendCmd(0, pad()); probe(s, 2) }),
		afterHandshakeOnly("CK/chunk_size_10_three_chunks", func(s *rtmpwire.Session) {
			s.SetChunkSize(smallChunk)
			s.Send(csMsg(2, 0), 3)
			s.Drain("createStream")
		}),
		afterHandshakeOnly("CK/chunk_size_1_every_byte", func(s *rtmpwire.Session) {
			s.SetChunkSize(1)
			s.Send(csMsg(2, 0), 3)
			s.Drain("createStream")
		}),
		csidCase("CK/csid_2", 2),
		csidCase("CK/csid_63", 63),
		csidCase("CK/csid_64_two_bytes", 64),
		csidCase("CK/csid_319_two_bytes", 319),
		csidCase("CK/csid_320_three_bytes", 320),
		csidCase("CK/csid_65599_three_bytes", 65599),
		afterHandshakeOnly("CK/stream_id_1_echoed", func(s *rtmpwire.Session) { s.Send(csMsg(2, 1), 3); s.Drain("createStream") }),
		afterHandshakeOnly("CK/stream_id_big_echoed", func(s *rtmpwire.Session) {
			s.Send(csMsg(2, 0x01020304), 3)
			s.Drain("createStream")
		}),
		tsCase("CK/ts_just_below_extended", 0xFFFFFE, 128),
		tsCase("CK/ts_extended_boundary", 0xFFFFFF, 128),
		tsCase("CK/ts_extended_large", 0x01000000, 128),
		tsCase("CK/ts_extended_max", 0xFFFFFFFF, 128),
		tsCase("CK/ts_extended_three_chunks", 0x01000000, smallChunk),
	}
}

// chunkContexts 是 fmt1、fmt2、fmt3 沿用上一个块头的用例，和完全没有上下文时的用例。
// 允许超长：这是用例清单，每一项是一个独立的用例，没有共用逻辑，拆开只会让同类用例分散。
func chunkContexts() []rtmpCase {
	first := func(s *rtmpwire.Session) { s.Send(csMsg(2, 0), 3); s.Drain("first") }
	body := func(txid float64) []byte { return rtmpwire.CreateStreamCmd(txid) }
	orphan := func(name string, raw []byte) rtmpCase {
		return afterHandshakeOnly(name, func(s *rtmpwire.Session) { s.Write(raw); s.Drain("orphan"); probe(s, 2) })
	}
	return []rtmpCase{
		afterHandshakeOnly("CK/fmt1_after_fmt0", func(s *rtmpwire.Session) {
			first(s)
			s.Write(append(rtmpwire.Fmt1Header(3, 5, uint32(len(body(3))), rtmpwire.TypeCmd), body(3)...))
			s.Drain("second")
		}),
		afterHandshakeOnly("CK/fmt2_after_fmt0", func(s *rtmpwire.Session) {
			first(s)
			s.Write(append(rtmpwire.Fmt2Header(3, 5), body(3)...))
			s.Drain("second")
		}),
		afterHandshakeOnly("CK/fmt3_reuses_previous_message_header", func(s *rtmpwire.Session) {
			first(s)
			s.Write(append(rtmpwire.Fmt3Header(3, false, 0), body(3)...))
			s.Drain("second")
		}),
		afterHandshakeOnly("CK/fmt3_after_extended_ts_message", func(s *rtmpwire.Session) {
			m := csMsg(2, 0)
			m.Timestamp = 0x01000000
			s.Send(m, 3)
			s.Drain("first")
			s.Write(append(rtmpwire.Fmt3Header(3, true, 0x01000000), body(3)...))
			s.Drain("second")
		}),
		orphan("CK/fmt1_noctx_zero_body", rtmpwire.Fmt1Header(9, 0, 0, rtmpwire.TypeCmd)),
		orphan("CK/fmt1_noctx_unknown_type", append(rtmpwire.Fmt1Header(9, 0, 5, 0xEE), 1, 2, 3, 4, 5)),
		orphan("CK/fmt2_noctx", rtmpwire.Fmt2Header(9, 7)),
		orphan("CK/fmt3_noctx", rtmpwire.Fmt3Header(9, false, 0)),
		afterHandshakeOnly("CK/bare_fmt3_then_command_bytes_become_payload", func(s *rtmpwire.Session) {
			first(s)
			s.Write(rtmpwire.Fmt3Header(3, false, 0))
			s.Drain("bare_fmt3")
			probe(s, 3)
		}),
	}
}

// chunkSizes 是 Set Chunk Size 取各种值、以及在消息中间变化的用例。
// 允许超长：这是用例清单，每一项是一个独立的用例，没有共用逻辑，拆开只会让同类用例分散。
func chunkSizes() []rtmpCase {
	withSize := func(name string, size uint32) rtmpCase {
		return afterHandshakeOnly(name, func(s *rtmpwire.Session) {
			s.SetChunkSize(size)
			s.Write(rtmpwire.Chunks(csMsg(2, 0), 3, rtmpwire.DefaultChunkSize))
			s.Drain("createStream")
		})
	}
	return []rtmpCase{
		withSize("CK/chunk_size_4096_larger_than_body", 4096),
		withSize("CK/chunk_size_max_uint32", 0xFFFFFFFF),
		withSize("CK/chunk_size_2_pow_31", 0x80000000),
		afterHandshakeOnly("CK/chunk_size_0_then_command", func(s *rtmpwire.Session) {
			s.SetChunkSize(0)
			s.Write(rtmpwire.Chunks(csMsg(2, 0), 3, rtmpwire.DefaultChunkSize))
			s.Drain("garbled")
		}),
		afterHandshakeOnly("CK/chunk_size_repeat_set", func(s *rtmpwire.Session) {
			s.SetChunkSize(smallChunk)
			s.SetChunkSize(smallChunk)
			s.SetChunkSize(rtmpwire.DefaultChunkSize)
			probe(s, 2)
		}),
		afterHandshakeOnly("CK/chunk_size_changes_mid_message", func(s *rtmpwire.Session) {
			s.SetChunkSize(smallChunk)
			payload := rtmpwire.CreateStreamCmd(2)
			s.Write(append(rtmpwire.Fmt0Header(3, 0, uint32(len(payload)), rtmpwire.TypeCmd, 0), payload[:smallChunk]...))
			s.Write(rtmpwire.Chunks(rtmpwire.Msg{Type: rtmpwire.TypeSetChunkSize, Payload: []byte{0, 0, 0, 5}}, 2, smallChunk))
			for rest := payload[smallChunk:]; len(rest) > 0; rest = rest[min(5, len(rest)):] {
				s.Write(append(rtmpwire.Fmt3Header(3, false, 0), rest[:min(5, len(rest))]...))
			}
			s.Drain("createStream")
		}),
		afterHandshakeOnly("CK/interleaved_two_messages", func(s *rtmpwire.Session) {
			s.SetChunkSize(smallChunk)
			a, b := rtmpwire.Chunks(csMsg(2, 0), 3, smallChunk), rtmpwire.Chunks(csMsg(3, 0), 4, smallChunk)
			hdr := len(rtmpwire.Fmt0Header(3, 0, 25, rtmpwire.TypeCmd, 0))
			s.Write(a[:hdr+smallChunk])
			s.Write(b[:hdr+smallChunk])
			s.Write(a[hdr+smallChunk:])
			s.Write(b[hdr+smallChunk:])
			s.Drain("both")
		}),
	}
}

// chunkAbnormal 是消息长度异常、未知消息类型和单块消息被长度字段截断的用例。
func chunkAbnormal() []rtmpCase {
	return []rtmpCase{
		afterHandshakeOnly("CK/body_shrinks_below_received", func(s *rtmpwire.Session) {
			s.Write(append(rtmpwire.Fmt0Header(3, 0, 200, rtmpwire.TypeCmd, 0), make([]byte, rtmpwire.DefaultChunkSize)...))
			s.Write(rtmpwire.Fmt1Header(3, 0, 50, rtmpwire.TypeCmd))
			s.Drain("after_shrink")
		}),
		afterHandshakeOnly("CK/body_size_zero_ignored", func(s *rtmpwire.Session) {
			s.Write(rtmpwire.Fmt0Header(3, 0, 0, rtmpwire.TypeCmd, 0))
			s.Drain("empty_message")
			probe(s, 2)
		}),
		afterHandshakeOnly("CK/body_size_huge_first_chunk_only", func(s *rtmpwire.Session) {
			s.Write(append(rtmpwire.Fmt0Header(5, 0, 0xFFFFFF, rtmpwire.TypeVideo, 1), make([]byte, rtmpwire.DefaultChunkSize)...))
			s.Drain("huge_started")
			probe(s, 2)
		}),
		afterHandshakeOnly("CK/message_type_0", func(s *rtmpwire.Session) {
			s.Send(rtmpwire.Msg{Type: 0, Payload: []byte{1, 2, 3}}, 4)
			probe(s, 2)
		}),
		afterHandshakeOnly("CK/message_type_255", func(s *rtmpwire.Session) {
			s.Send(rtmpwire.Msg{Type: 0xFF, Payload: []byte{1, 2, 3}}, 4)
			probe(s, 2)
		}),
		afterHandshakeOnly("CK/two_messages_one_write", func(s *rtmpwire.Session) {
			s.Write(append(rtmpwire.Chunks(csMsg(2, 0), 3, rtmpwire.DefaultChunkSize), rtmpwire.Chunks(csMsg(3, 0), 3, rtmpwire.DefaultChunkSize)...))
			s.Drain("both")
		}),
	}
}

// chunkLimits 是单块特别大时的用例：服务端要把整块攒齐才解析，攒的数据超过 4 MiB 就会断开连接。
func chunkLimits() []rtmpCase {
	bigBody := func(name string, size int) rtmpCase {
		return afterHandshakeOnly(name, func(s *rtmpwire.Session) {
			s.SetChunkSize(bigChunkSize)
			s.Write(append(rtmpwire.Fmt0Header(4, 0, uint32(size), 0xFF, 0), make([]byte, size)...))
			s.Drain("after_big_chunk")
			probe(s, 2)
		})
	}
	return []rtmpCase{
		bigBody("CK/single_chunk_3mib_accepted", okBodyLen),
		bigBody("CK/single_chunk_6mib_closes", tooBigBodyLen),
	}
}

// chunkSplits 是同样的字节被切成很小的几次写入时，服务端必须得到同样结果的用例。
func chunkSplits() []rtmpCase {
	raw := func(csid uint32, ts uint32) []byte {
		m := csMsg(2, 0)
		m.Timestamp = ts
		return rtmpwire.Chunks(m, csid, rtmpwire.DefaultChunkSize)
	}
	split := func(name string, csid, ts uint32, sizes ...int) rtmpCase {
		return afterHandshakeOnly(name, func(s *rtmpwire.Session) {
			splitWrites(s, raw(csid, ts), sizes...)
			s.Drain("createStream")
		})
	}
	return []rtmpCase{
		split("CK/split_inside_basic_header_2byte", 100, 0, 1),
		split("CK/split_inside_basic_header_3byte", 400, 0, 1),
		split("CK/split_after_3byte_header_first_two", 400, 0, 2),
		split("CK/split_inside_message_header", 3, 0, 1, 5),
		split("CK/split_inside_extended_ts", 3, 0x01000000, 12, 2),
		split("CK/split_inside_payload", 3, 0, 12, 10),
		afterHandshakeOnly("CK/every_byte_separately", func(s *rtmpwire.Session) {
			for _, b := range raw(3, 0) {
				s.Write([]byte{b})
			}
			s.Drain("createStream")
		}),
	}
}
