package scenarios

import (
	"fmt"
	"strconv"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// raceStreamBase 是同名推流争用用例里流名的前缀，后面接用例自己的后缀。
const raceStreamBase = "race_"

// raceCase 让 pushers 个推流端先都推流成功（都还没发媒体，所以谁也没登记），再让 winner 先发媒体、
// 其余的按顺序接着发。官方版在每一路流“元数据和媒体包到齐、登记到媒体源表”的时候才判断重名：
// 后登记的那一路登记失败，连接被服务端断开，先登记的那一路照常。
// 随后播放端拉流，winner 再推一小段，用来确认播放端拿到的是先登记的那一路。
func raceCase(e *w.Env, stream string, pushers, winner int) (roles, error) {
	pubs := make([]*w.Session, pushers)
	for i := range pubs {
		p, err := startPublisher(e, stream)
		if err != nil {
			return nil, err
		}
		pubs[i] = p
	}
	pushMedia(pubs[winner], "media")
	for i, p := range pubs {
		if i != winner {
			pushMedia(p, "media")
		}
	}
	player, err := playUntilFound(e, stream)
	if err != nil {
		return nil, err
	}
	pushMore(pubs[winner], "more")
	player.Drain("live", w.Quiet(settleQuiet))
	rs := roles{"player": player}
	for i, p := range pubs {
		rs[fmt.Sprintf("pusher%d", i)] = p
	}
	return rs, nil
}

// publishRaceCases 是几路推流同时拿到同一个流名的写入权之后抢着登记的表现：
// 两路时先推的赢、后推的被断开；第二路先推时第二路赢、第一路被断开；三路时只有最先登记的那一路留下。
func publishRaceCases() []rtmpCase {
	return []rtmpCase{
		multi("PR/second_pusher_is_kicked", func(e *w.Env) (roles, error) {
			return raceCase(e, raceStreamBase+"two", 2, 0)
		}),
		multi("PR/first_pusher_is_kicked_when_second_registers_first", func(e *w.Env) (roles, error) {
			return raceCase(e, raceStreamBase+"swap", 2, 1)
		}),
		multi("PR/two_late_pushers_are_kicked", func(e *w.Env) (roles, error) {
			return raceCase(e, raceStreamBase+"three", 3, 0)
		}),
	}
}

// PublishRaceGroups 返回同名推流争用用例组：只有登记表真正处理了登记冲突，这组用例才会通过，
// 所以不放进协议层的回放（那里的登记表是测试替身），只在黑盒和 internal/rtmpmedia 的回放里跑。
func PublishRaceGroups() []RTMPGroup {
	return []RTMPGroup{{
		Name:  "TestRTMP_publishRace",
		Start: harness.StartOptions{ExtraOverlays: overlays("general", "maxStreamWaitMS", strconv.Itoa(cmdStreamWait))},
		Run:   plain(publishRaceCases, maskServerName()),
	}}
}
