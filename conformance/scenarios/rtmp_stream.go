package scenarios

import (
	"fmt"
	"time"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// 多连接用例用到的固定取值。
const (
	// retryLimit 是“轮询等某个状态出现”的最长时间。
	retryLimit = 12 * time.Second

	// retryGap 是两次轮询之间的间隔。
	retryGap = 150 * time.Millisecond

	// settleQuiet 是推完媒体之后等服务端处理完的静默时长。
	settleQuiet = 500 * time.Millisecond

	// streamNameBase 是多连接用例里流名的公共前缀，后面接用例自己的后缀，避免用例之间互相干扰。
	streamNameBase = "st_"
)

// roles 是一个多连接用例里各个角色（推流端、播放器……）的会话，结果文档按角色名汇总。
type roles map[string]*w.Session

// multi 把多连接用例包成 rtmpCase：fn 返回各角色的会话，任何一个角色出过错就让用例失败。
func multi(name string, fn func(e *w.Env) (roles, error)) rtmpCase {
	return rtmpCase{name: name, run: func(e *w.Env) (any, error) {
		rs, err := fn(e)
		if err != nil {
			return nil, err
		}
		out := map[string]any{}
		for role, s := range rs {
			if err := s.Err(); err != nil {
				return nil, fmt.Errorf("角色 %s: %w", role, err)
			}
			out[role] = s.Result()
		}
		return out, nil
	}}
}

// dialReady 新开一条连接，完成握手、connect 和 createStream。
func dialReady(e *w.Env) (*w.Session, error) {
	s, err := e.Dial()
	if err != nil {
		return nil, err
	}
	readyPublish(s)
	return s, nil
}

// startPublisher 新开一条推流连接并发出 publish，等第一条 onStatus。
func startPublisher(e *w.Env, stream string) (*w.Session, error) {
	s, err := dialReady(e)
	if err != nil {
		return nil, err
	}
	publishAs(s, stream)
	return s, nil
}

// pushMedia 推元数据、两个序列头、一个关键帧、一帧音频和一个非关键帧，随后等服务端处理完。
func pushMedia(s *w.Session, phase string) {
	const videoCSID, audioCSID, dataCSID = 7, 6, 4
	s.Send(w.Msg{Type: w.TypeData, Stream: w.MediaStream, Payload: w.SetDataFrame(w.Metadata())}, dataCSID)
	s.Send(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Payload: w.H264Config()}, videoCSID)
	s.Send(w.Msg{Type: w.TypeAudio, Stream: w.MediaStream, Payload: w.AACConfig()}, audioCSID)
	s.Send(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Payload: w.H264Key()}, videoCSID)
	s.Send(w.Msg{Type: w.TypeAudio, Stream: w.MediaStream, Timestamp: 0, Payload: w.AACFrame()}, audioCSID)
	s.Send(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Timestamp: 40, Payload: w.H264Inter()}, videoCSID)
	s.Drain(phase, w.Quiet(settleQuiet))
}

// pushMore 再推一个非关键帧和一帧音频：播放器已经挂上之后，用来看实时转发的内容。
func pushMore(s *w.Session, phase string) {
	s.Send(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Timestamp: 80, Payload: w.H264Inter()}, 7)
	s.Send(w.Msg{Type: w.TypeAudio, Stream: w.MediaStream, Timestamp: 23, Payload: w.AACFrame()}, 6)
	s.Drain(phase, w.Quiet(settleQuiet))
}

// playOn 在已经 connect 的连接上发 play，等第一条 onStatus 之后再收完紧跟着的消息。
func playOn(s *w.Session, stream string) {
	s.SendCmd(w.MediaStream, w.PlayCmd(4, stream))
	s.Drain("play", untilStatus()...)
}

// startPlayer 新开一条连接并 play 指定的流。
func startPlayer(e *w.Env, stream string) (*w.Session, error) {
	s, err := dialReady(e)
	if err != nil {
		return nil, err
	}
	playOn(s, stream)
	return s, nil
}

// retrySession 反复用 attempt 新开连接做同一件事，直到 attempt 返回 true（或超时），返回成功的那条连接；
// 失败的连接不进结果，这样金样里只留最终的稳定状态，不受服务端处理先后的影响。
func retrySession(e *w.Env, attempt func(*w.Env) (*w.Session, bool, error)) (*w.Session, error) {
	deadline := time.Now().Add(retryLimit)
	for {
		s, ok, err := attempt(e)
		if err != nil {
			return nil, err
		}
		if ok {
			return s, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("等待 %s 仍未出现预期状态", retryLimit)
		}
		time.Sleep(retryGap)
	}
}

// publishUntil 反复尝试推同一路流，直到收到状态码 want（比如旧推流端被服务端处理完之后，新推流端能推上来）。
func publishUntil(e *w.Env, stream, want string) (*w.Session, error) {
	return retrySession(e, func(e *w.Env) (*w.Session, bool, error) {
		s, err := startPublisher(e, stream)
		if err != nil {
			return nil, false, err
		}
		return s, s.Saw(want), nil
	})
}

// playUntilFound 反复尝试播放同一路流，直到播放成功：用来等推流端的媒体被服务端登记出来。
func playUntilFound(e *w.Env, stream string) (*w.Session, error) {
	return retrySession(e, func(e *w.Env) (*w.Session, bool, error) {
		s, err := startPlayer(e, stream)
		if err != nil {
			return nil, false, err
		}
		return s, s.Saw("NetStream.Play.Reset"), nil
	})
}

// streamCases 汇总需要多条连接配合的推流、播放用例。
func streamCases() []rtmpCase {
	out := publishRoleCases()
	out = append(out, playRoleCases()...)
	return append(out, takeoverCases()...)
}

// publishRoleCases 是同名流被多个推流端争用时的表现。
// 允许超长：这是用例清单，每一项是一个独立的用例，没有共用逻辑，拆开只会让同类用例分散。
func publishRoleCases() []rtmpCase {
	return []rtmpCase{
		multi("CM/publish_second_same_stream_before_media", func(e *w.Env) (roles, error) {
			a, err := startPublisher(e, streamNameBase+"dup0")
			if err != nil {
				return nil, err
			}
			b, err := startPublisher(e, streamNameBase+"dup0")
			return roles{"first": a, "second": b}, err
		}),
		multi("CM/publish_second_same_stream_after_media", func(e *w.Env) (roles, error) {
			a, err := startPublisher(e, streamNameBase+"dup1")
			if err != nil {
				return nil, err
			}
			pushMedia(a, "media")
			b, err := startPublisher(e, streamNameBase+"dup1")
			return roles{"first": a, "second": b}, err
		}),
		multi("CM/publish_other_stream_while_first_active", func(e *w.Env) (roles, error) {
			a, err := startPublisher(e, streamNameBase+"dup2")
			if err != nil {
				return nil, err
			}
			pushMedia(a, "media")
			b, err := startPublisher(e, streamNameBase+"dup2_other")
			return roles{"first": a, "second": b}, err
		}),
		multi("CM/publish_again_after_deletestream", func(e *w.Env) (roles, error) {
			a, err := startPublisher(e, streamNameBase+"redo")
			if err != nil {
				return nil, err
			}
			pushMedia(a, "media")
			a.SendCmd(w.MediaStream, w.DeleteStreamCmd(5, 1))
			a.Drain("deleteStream", untilStatus()...)
			b, err := publishUntil(e, streamNameBase+"redo", "NetStream.Publish.Start")
			return roles{"first": a, "second": b}, err
		}),
	}
}

// playRoleCases 是播放器挂到已有流上的各种表现：先收到什么、实时转发什么、播放器乱发媒体时怎样。
// 允许超长：这是用例清单，每一项是一个独立的用例，没有共用逻辑，拆开只会让同类用例分散。
func playRoleCases() []rtmpCase {
	return []rtmpCase{
		multi("CM/play_existing_stream", func(e *w.Env) (roles, error) {
			a, err := startPublisher(e, streamNameBase+"p0")
			if err != nil {
				return nil, err
			}
			pushMedia(a, "media")
			p, err := playUntilFound(e, streamNameBase+"p0")
			if err != nil {
				return nil, err
			}
			pushMore(a, "more")
			p.Drain("live", w.Quiet(settleQuiet))
			return roles{"publisher": a, "player": p}, nil
		}),
		multi("CM/two_players_same_stream", func(e *w.Env) (roles, error) {
			a, err := startPublisher(e, streamNameBase+"p1")
			if err != nil {
				return nil, err
			}
			pushMedia(a, "media")
			p1, err := playUntilFound(e, streamNameBase+"p1")
			if err != nil {
				return nil, err
			}
			p2, err := startPlayer(e, streamNameBase+"p1")
			if err != nil {
				return nil, err
			}
			pushMore(a, "more")
			p1.Drain("live", w.Quiet(settleQuiet))
			p2.Drain("live", w.Quiet(settleQuiet))
			return roles{"publisher": a, "player1": p1, "player2": p2}, nil
		}),
		multi("CM/player_waits_for_late_publisher", func(e *w.Env) (roles, error) {
			p, err := dialReady(e)
			if err != nil {
				return nil, err
			}
			p.SendCmd(w.MediaStream, w.PlayCmd(4, streamNameBase+"late"))
			a, err := startPublisher(e, streamNameBase+"late")
			if err != nil {
				return nil, err
			}
			pushMedia(a, "media")
			p.Drain("play", untilStatus()...)
			return roles{"publisher": a, "player": p}, nil
		}),
		multi("CM/player_sends_media_closes", func(e *w.Env) (roles, error) {
			a, err := startPublisher(e, streamNameBase+"p3")
			if err != nil {
				return nil, err
			}
			pushMedia(a, "media")
			p, err := playUntilFound(e, streamNameBase+"p3")
			if err != nil {
				return nil, err
			}
			p.Send(w.Msg{Type: w.TypeAudio, Stream: w.MediaStream, Payload: w.AACFrame()}, 6)
			p.Drain("after_media", w.Quiet(settleQuiet))
			return roles{"publisher": a, "player": p}, nil
		}),
		multi("CM/publisher_closes_player_is_closed", func(e *w.Env) (roles, error) {
			a, err := startPublisher(e, streamNameBase+"p4")
			if err != nil {
				return nil, err
			}
			pushMedia(a, "media")
			p, err := playUntilFound(e, streamNameBase+"p4")
			if err != nil {
				return nil, err
			}
			a.SendCmd(w.MediaStream, w.DeleteStreamCmd(5, 1))
			a.Drain("deleteStream", untilStatus()...)
			p.Drain("after_delete", w.Quiet(settleQuiet), w.UntilClosed(), w.MaxWait(5*time.Second))
			return roles{"publisher": a, "player": p}, nil
		}),
	}
}

// takeoverCases 是推流端异常断开之后，服务端为它保留流（续推）的行为：旧推流端的连接被丢弃，
// 新推流端能接管同名流，播放器不被断开。
func takeoverCases() []rtmpCase {
	return []rtmpCase{
		multi("CM/publish_takeover_after_abrupt_close", func(e *w.Env) (roles, error) {
			a, err := startPublisher(e, streamNameBase+"tk0")
			if err != nil {
				return nil, err
			}
			pushMedia(a, "media")
			p, err := playUntilFound(e, streamNameBase+"tk0")
			if err != nil {
				return nil, err
			}
			a.Close()
			b, err := publishUntil(e, streamNameBase+"tk0", "NetStream.Publish.Start")
			if err != nil {
				return nil, err
			}
			pushMedia(b, "media")
			p.Drain("live", w.Quiet(settleQuiet))
			return roles{"player": p, "takeover": b}, nil
		}),
		multi("CM/publish_abrupt_close_without_media", func(e *w.Env) (roles, error) {
			a, err := startPublisher(e, streamNameBase+"tk1")
			if err != nil {
				return nil, err
			}
			a.Close()
			b, err := publishUntil(e, streamNameBase+"tk1", "NetStream.Publish.Start")
			return roles{"takeover": b}, err
		}),
	}
}
