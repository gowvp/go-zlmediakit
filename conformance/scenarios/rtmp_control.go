package scenarios

import (
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// 控制消息用例里用到的固定取值。
const (
	// ackProbeSize 是确认消息用例里每条填充消息的负载长度。
	ackProbeSize = 20000

	// ackBigChunk 是发送大负载时用的块大小，只为了少切几块、让用例快一点。
	ackBigChunk = 65536

	// unknownType 是服务端不处理的消息类型，只用来产生“收到了这么多字节”的效果。
	unknownType = 0xEE
)

// ctrl 发一条控制类消息（块流 2），再发一个探针确认连接状态。
func ctrl(name string, typ uint8, payload []byte) rtmpCase {
	return afterHandshakeOnly(name, func(s *rtmpwire.Session) {
		s.Send(rtmpwire.Msg{Type: typ, Payload: payload}, 2)
		s.Drain("after")
		probe(s, 2)
	})
}

// userEvent 发一条用户控制消息：事件类型加数据。
func userEvent(name string, event uint16, data []byte) rtmpCase {
	return afterHandshakeOnly(name, func(s *rtmpwire.Session) {
		s.UserControl(event, data)
		s.Drain("after")
		probe(s, 2)
	})
}

// u32 返回 4 字节大端整数。
func u32(v uint32) []byte { return []byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)} }

// filler 返回 n 个字节的填充数据。
func filler(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i)
	}
	return b
}

// controlCases 覆盖每种协议控制消息和用户控制事件的正常、过短、多余字节情形，
// 以及确认窗口大小的夹取规则和聚合消息。
func controlCases() []rtmpCase {
	out := controlMessages()
	out = append(out, controlEvents()...)
	out = append(out, controlAcks()...)
	return append(out, controlAggregates()...)
}

// controlMessages 是 Set Chunk Size、Ack、窗口大小、对端带宽、Abort 的用例。
func controlMessages() []rtmpCase {
	return []rtmpCase{
		ctrl("CT/set_chunk_3_bytes_closes", rtmpwire.TypeSetChunkSize, []byte{0, 0, 1}),
		ctrl("CT/set_chunk_5_bytes_ok", rtmpwire.TypeSetChunkSize, []byte{0, 0, 0, 128, 9}),
		ctrl("CT/ack_ok", rtmpwire.TypeAck, u32(12345)),
		ctrl("CT/ack_extra_bytes", rtmpwire.TypeAck, append(u32(12345), 1, 2)),
		ctrl("CT/ack_3_bytes_closes", rtmpwire.TypeAck, []byte{0, 0, 1}),
		ctrl("CT/win_size_ok", rtmpwire.TypeWinAckSize, u32(2500000)),
		ctrl("CT/win_size_3_bytes_closes", rtmpwire.TypeWinAckSize, []byte{0, 0, 1}),
		ctrl("CT/peer_bw_ok", rtmpwire.TypePeerBW, append(u32(2500000), 2)),
		ctrl("CT/peer_bw_4_bytes_closes", rtmpwire.TypePeerBW, u32(2500000)),
		ctrl("CT/abort_ignored", rtmpwire.TypeAbort, u32(3)),
		ctrl("CT/unknown_type_ignored", unknownType, []byte{1, 2, 3}),
	}
}

// controlEvents 是各种用户控制事件的用例。
func controlEvents() []rtmpCase {
	return []rtmpCase{
		userEvent("CT/ping_request_answered", rtmpwire.EventPingRequest, u32(0x01020304)),
		userEvent("CT/ping_request_extra_bytes", rtmpwire.EventPingRequest, append(u32(0x0A0B0C0D), 1, 2)),
		userEvent("CT/ping_request_3_bytes_closes", rtmpwire.EventPingRequest, []byte{1, 2, 3}),
		afterHandshakeOnly("CT/ping_request_twice_one_write", func(s *rtmpwire.Session) {
			one := rtmpwire.Chunks(rtmpwire.Msg{Type: rtmpwire.TypeUserControl, Payload: append([]byte{0, 6}, u32(7)...)}, 2, 128)
			s.Write(append(append([]byte{}, one...), one...))
			s.Drain("pings")
		}),
		userEvent("CT/ping_response_ignored", rtmpwire.EventPingReply, u32(5)),
		userEvent("CT/ping_response_3_bytes_closes", rtmpwire.EventPingReply, []byte{1, 2, 3}),
		userEvent("CT/stream_begin_ok", rtmpwire.EventStreamBegin, u32(1)),
		userEvent("CT/stream_begin_3_bytes_ignored", rtmpwire.EventStreamBegin, []byte{1, 2, 3}),
		afterHandshakeOnly("CT/stream_begin_changes_control_stream_id", func(s *rtmpwire.Session) {
			s.UserControl(rtmpwire.EventStreamBegin, u32(7))
			s.UserControl(rtmpwire.EventPingRequest, u32(9))
			s.Drain("ping_after_begin")
		}),
		userEvent("CT/stream_eof_ok", rtmpwire.EventStreamEOF, u32(1)),
		userEvent("CT/stream_eof_3_bytes_closes", rtmpwire.EventStreamEOF, []byte{1, 2, 3}),
		userEvent("CT/stream_dry_ok", rtmpwire.EventStreamDry, u32(1)),
		userEvent("CT/stream_dry_3_bytes_closes", rtmpwire.EventStreamDry, []byte{1, 2, 3}),
		userEvent("CT/set_buffer_length_ok", rtmpwire.EventSetBuffer, append(u32(1), u32(3000)...)),
		userEvent("CT/set_buffer_length_empty", rtmpwire.EventSetBuffer, nil),
		userEvent("CT/stream_recorded_ignored", rtmpwire.EventRecorded, u32(1)),
		userEvent("CT/event_unknown_99", 99, u32(1)),
		ctrl("CT/event_1_byte_payload_closes", rtmpwire.TypeUserControl, []byte{0}),
	}
}

// ackTotal 发 count 条负载为 size 字节的未知类型消息，累计 count*size 字节会被服务端算进收到的字节数。
func ackTotal(s *rtmpwire.Session, count, size int) {
	for range count {
		s.Send(rtmpwire.Msg{Type: unknownType, Stream: 1, Payload: filler(size)}, 6)
	}
}

// controlAcks 是确认窗口大小的夹取与确认消息发出时机的用例。
// 允许超长：这是用例清单，每一项是一个独立的用例，没有共用逻辑，拆开只会让同类用例分散。
func controlAcks() []rtmpCase {
	win := func(s *rtmpwire.Session, v uint32) {
		s.Send(rtmpwire.Msg{Type: rtmpwire.TypeWinAckSize, Payload: u32(v)}, 2)
	}
	return []rtmpCase{
		afterHandshakeOnly("CT/win_size_default_no_ack", func(s *rtmpwire.Session) {
			s.SetChunkSize(ackBigChunk)
			ackTotal(s, 2, ackProbeSize)
			s.Drain("no_ack_expected")
		}),
		afterHandshakeOnly("CT/win_size_1_clamped_to_32768", func(s *rtmpwire.Session) {
			s.SetChunkSize(ackBigChunk)
			win(s, 1)
			ackTotal(s, 1, ackProbeSize)
			s.Drain("20000_bytes")
			ackTotal(s, 1, ackProbeSize)
			s.Drain("40000_bytes")
			ackTotal(s, 1, ackProbeSize)
			s.Drain("60000_bytes")
			ackTotal(s, 1, ackProbeSize)
			s.Drain("80000_bytes")
		}),
		afterHandshakeOnly("CT/win_size_exact_threshold", func(s *rtmpwire.Session) {
			s.SetChunkSize(ackBigChunk)
			win(s, 65536)
			ackTotal(s, 1, 65535)
			s.Drain("one_below")
			ackTotal(s, 1, 1)
			s.Drain("at_threshold")
		}),
		afterHandshakeOnly("CT/win_size_max_clamped_to_1310720", func(s *rtmpwire.Session) {
			s.SetChunkSize(ackBigChunk)
			win(s, 0xFFFFFFFF)
			ackTotal(s, 1, 1310719)
			s.Drain("one_below_clamp")
			ackTotal(s, 1, 1)
			s.Drain("at_clamp")
		}),
		afterHandshakeOnly("CT/win_size_zero_disables_ack", func(s *rtmpwire.Session) {
			s.SetChunkSize(ackBigChunk)
			win(s, 0)
			ackTotal(s, 3, ackProbeSize)
			s.Drain("zero_window")
		}),
		afterHandshakeOnly("CT/win_size_then_commands_counted", func(s *rtmpwire.Session) {
			win(s, 32768)
			for i := range 1400 {
				s.SendCmd(0, rtmpwire.CreateStreamCmd(float64(i+2)))
			}
			s.Drain("many_commands", rtmpwire.Summary())
		}),
	}
}

// subMessage 编码聚合消息里的一条子消息：11 字节头、数据、4 字节前一条标签的长度。
func subMessage(typ uint8, ts uint32, payload []byte) []byte {
	h := []byte{
		typ, byte(len(payload) >> 16), byte(len(payload) >> 8), byte(len(payload)),
		byte(ts >> 16), byte(ts >> 8), byte(ts), byte(ts >> 24), 0, 0, 0,
	}
	return rtmpwire.Cat(h, payload, u32(uint32(11+len(payload))))
}

// controlAggregates 是聚合消息的用例：正常拆分、嵌套被拒、数据被截断。
func controlAggregates() []rtmpCase {
	agg := func(name string, payload []byte) rtmpCase {
		return afterHandshakeOnly(name, func(s *rtmpwire.Session) {
			s.Send(rtmpwire.Msg{Type: rtmpwire.TypeAggregate, Stream: 0, Payload: payload}, 4)
			s.Drain("aggregate")
			probe(s, 9)
		})
	}
	cs := func(txid float64) []byte { return subMessage(rtmpwire.TypeCmd, 0, rtmpwire.CreateStreamCmd(txid)) }
	truncated := cs(5)[:len(cs(5))-6]
	return []rtmpCase{
		agg("CT/aggregate_one_command", cs(2)),
		agg("CT/aggregate_two_commands", rtmpwire.Cat(cs(2), cs(3))),
		agg("CT/aggregate_nested_closes", subMessage(rtmpwire.TypeAggregate, 0, cs(2))),
		agg("CT/aggregate_truncated_sub_ignored", truncated),
		agg("CT/aggregate_shorter_than_header", []byte{1, 2, 3, 4, 5}),
		agg("CT/aggregate_unknown_sub_type", subMessage(unknownType, 0, []byte{1, 2, 3})),
		agg("CT/aggregate_media_sub_before_publish", subMessage(rtmpwire.TypeAudio, 0, []byte{0xAF, 0x01, 0x21})),
	}
}
