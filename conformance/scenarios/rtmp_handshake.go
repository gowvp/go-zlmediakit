package scenarios

import (
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// afterHandshake 在握手完成之后发一条 createStream，确认连接能正常处理命令。
func afterHandshake(s *rtmpwire.Session) {
	s.SendCmd(0, rtmpwire.CreateStreamCmd(2))
	s.Drain("createStream")
}

// withC1 用给定的 C1 做完整握手，再检查连接能否处理命令。
func withC1(name string, c1 []byte) rtmpCase {
	return single(name, func(s *rtmpwire.Session) {
		s.Handshake(c1)
		afterHandshake(s)
	})
}

// rawC0C1 发一段原始的 C0+C1 字节（C0 可以是任意值），然后观察服务端的反应。
func rawC0C1(name string, c0 byte, c1 []byte) rtmpCase {
	return single(name, func(s *rtmpwire.Session) {
		s.Write(append([]byte{c0}, c1...))
		s.Drain("after_c0c1")
	})
}

// handshakeCases 是握手阶段的全部用例：简单握手、复杂握手（两种布局、摘要偏移的边界）、
// 摘要不对时回退、C0 不是 3、数据不完整或分段到达、C2 缺失或过短。
// 允许超长：这是用例清单，每一项是一个独立的用例，没有共用逻辑，拆开只会让同类用例分散。
func handshakeCases() []rtmpCase {
	c1 := rtmpwire.SimpleC1()
	return []rtmpCase{
		single("HS/simple", func(s *rtmpwire.Session) { s.HandshakeSimple(); s.Connect(rtmpwire.DefaultApp) }),
		single("HS/complex_schema0", func(s *rtmpwire.Session) {
			s.Handshake(rtmpwire.ComplexC1(0, 100))
			s.Connect(rtmpwire.DefaultApp)
		}),
		single("HS/complex_schema1", func(s *rtmpwire.Session) {
			s.Handshake(rtmpwire.ComplexC1(1, 100))
			s.Connect(rtmpwire.DefaultApp)
		}),
		withC1("HS/complex_schema0_offset0", rtmpwire.ComplexC1(0, 0)),
		withC1("HS/complex_schema0_offset727", rtmpwire.ComplexC1(0, 727)),
		withC1("HS/complex_schema1_offset0", rtmpwire.ComplexC1(1, 0)),
		withC1("HS/complex_schema1_offset727", rtmpwire.ComplexC1(1, 727)),
		withC1("HS/complex_bad_digest", rtmpwire.BadDigestC1()),
		withC1("HS/simple_nonzero_time", append([]byte{0, 0, 0x12, 0x34, 0, 0, 0, 0}, c1[8:]...)),
		rawC0C1("HS/c0_6", 6, c1),
		rawC0C1("HS/c0_0", 0, c1),
		rawC0C1("HS/c0_ff", 0xff, c1),
		single("HS/c0_only", func(s *rtmpwire.Session) { s.Write([]byte{3}); s.Drain("after_c0") }),
		single("HS/c0c1_half", func(s *rtmpwire.Session) { s.Write(append([]byte{3}, c1[:700]...)); s.Drain("after_half") }),
		single("HS/c0c1_last_byte_late", func(s *rtmpwire.Session) {
			s.Write(append([]byte{3}, c1[:len(c1)-1]...))
			s.Drain("before_last_byte")
			s.Write(c1[len(c1)-1:])
			s.ReadHandshake(c1)
			s.SendC2()
			afterHandshake(s)
		}),
		single("HS/c0c1_byte_by_byte", func(s *rtmpwire.Session) {
			for _, b := range append([]byte{3}, c1...) {
				s.Write([]byte{b})
			}
			s.ReadHandshake(c1)
			s.SendC2()
			afterHandshake(s)
		}),
		single("HS/c0c1_twice", func(s *rtmpwire.Session) {
			s.Write(append(append([]byte{3}, c1...), append([]byte{3}, c1...)...))
			s.ReadHandshake(c1)
			s.SkipC2()
			afterHandshake(s)
		}),
		single("HS/no_c2_command_swallowed", func(s *rtmpwire.Session) {
			s.Write(append([]byte{3}, c1...))
			s.ReadHandshake(c1)
			s.SendCmd(0, rtmpwire.ConnectCmd(rtmpwire.DefaultApp))
			s.Drain("connect_without_c2")
		}),
		single("HS/c2_short_then_rest", func(s *rtmpwire.Session) {
			s.Write(append([]byte{3}, c1...))
			s.ReadHandshake(c1)
			s.Write(c1[:100])
			s.Drain("after_short_c2")
			s.Write(c1[100:])
			s.SkipC2()
			afterHandshake(s)
		}),
		single("HS/c2_with_command_in_same_write", func(s *rtmpwire.Session) {
			s.Write(append([]byte{3}, c1...))
			s.ReadHandshake(c1)
			cmd := rtmpwire.Chunks(rtmpwire.Msg{Type: rtmpwire.TypeCmd, Payload: rtmpwire.CreateStreamCmd(2)}, 3, rtmpwire.DefaultChunkSize)
			s.Write(append(append([]byte{}, c1...), cmd...))
			s.SkipC2()
			s.Drain("createStream")
		}),
	}
}
