package scenarios

import (
	"time"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// 超时用例用到的固定取值。
const (
	// timeoutSec 是超时组把 rtmp.handshakeSecond 与 rtmp.keepAliveSecond 都改成的秒数。
	timeoutSec = 2

	// closeWait 是等服务端因超时主动断开连接的最长时间：服务端每隔几秒才检查一次，要留足余量。
	closeWait = 12 * time.Second

	// keepAliveRounds 与 keepAliveGap 决定“一直有数据往来”的用例持续多久：总时长远大于 timeoutSec。
	keepAliveRounds = 10
	keepAliveGap    = 500 * time.Millisecond
)

// untilServerCloses 是等服务端主动断开的 Drain 参数。
func untilServerCloses() []w.DrainOpt {
	return []w.DrainOpt{w.UntilClosed(), w.MaxWait(closeWait)}
}

// timeoutCases 是握手超时与保活超时：没握手、握手后没动静、连上没推流播放、推流端没数据都会被服务端断开；
// 一直有数据往来的推流端和只收不发的播放器不会被断开。
// 允许超长：这是用例清单，每一项是一个独立的用例，没有共用逻辑，拆开只会让同类用例分散。
func timeoutCases() []rtmpCase {
	return []rtmpCase{
		single("TO/no_bytes_closes", func(s *w.Session) { s.Drain("idle", untilServerCloses()...) }),
		single("TO/handshake_only_closes", func(s *w.Session) {
			s.HandshakeSimple()
			s.Drain("idle", untilServerCloses()...)
		}),
		setup("TO/connected_not_publishing_closes", func(s *w.Session) { s.Drain("idle", untilServerCloses()...) }),
		setup("TO/publisher_idle_closes", func(s *w.Session) {
			s.SendCmd(0, w.CreateStreamCmd(2))
			publishAs(s, "to_idle")
			s.Drain("idle", untilServerCloses()...)
		}),
		setup("TO/publisher_with_traffic_stays", func(s *w.Session) {
			s.SendCmd(0, w.CreateStreamCmd(2))
			publishAs(s, "to_traffic")
			for range keepAliveRounds {
				s.UserControl(w.EventPingRequest, []byte{0, 0, 0, 1})
				time.Sleep(keepAliveGap) // 这里的等待是用例输入（让连接持续有数据往来），不是在等某个结果
			}
			s.Drain("replies")
			probe(s, 9)
		}),
		multi("TO/player_idle_stays", func(e *w.Env) (roles, error) {
			a, err := startPublisher(e, "to_player")
			if err != nil {
				return nil, err
			}
			pushMedia(a, "media")
			p, err := playUntilFound(e, "to_player")
			if err != nil {
				return nil, err
			}
			for range keepAliveRounds {
				pushMore(a, "more")
				time.Sleep(keepAliveGap) // 同上：推流端持续推流，播放器自己一直不发数据
			}
			p.Drain("live", w.Summary())
			probe(p, 9)
			return roles{"publisher": a, "player": p}, nil
		}),
		multi("TO/publisher_timeout_allows_takeover", func(e *w.Env) (roles, error) {
			a, err := startPublisher(e, "to_takeover")
			if err != nil {
				return nil, err
			}
			pushMedia(a, "media")
			a.Drain("idle", untilServerCloses()...)
			b, err := publishUntil(e, "to_takeover", "NetStream.Publish.Start")
			return roles{"first": a, "takeover": b}, err
		}),
	}
}
