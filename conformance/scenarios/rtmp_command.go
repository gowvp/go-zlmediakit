package scenarios

import (
	"math"
	"strings"
	"time"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// 命令流程用例用到的固定取值。
const (
	// cmdStreamWait 是命令组把 general.maxStreamWaitMS 改成的毫秒数：播放一路不存在的流时，服务端最多等这么久才回“流不存在”。
	cmdStreamWait = 1500

	// statusWait 是等待服务端回复 onStatus 的最长静默时间，要大于 cmdStreamWait。
	statusWait = 6 * time.Second

	// longStreamName 的长度：测试服务端对超长流名的处理。
	longStreamNameLen = 4000
)

// untilStatus 是等 onStatus 的 Drain 参数：第一条 onStatus 到达后再收一小会儿就结束。
func untilStatus() []w.DrainOpt {
	return []w.DrainOpt{w.Quiet(statusWait), w.StopAfter(w.IsAnyStatus)}
}

// readyPublish 完成握手、connect 和 createStream，返回可以直接发 publish 的会话。
func readyPublish(s *w.Session) {
	s.Setup()
	s.SendCmd(0, w.CreateStreamCmd(2))
	s.Drain("createStream")
}

// publishAs 发 publish 命令，流名为 name，等第一条 onStatus。
func publishAs(s *w.Session, name string) {
	s.SendCmd(w.MediaStream, w.PublishCmd(3, name, "live"))
	s.Drain("publish", untilStatus()...)
}

// commandCases 汇总命令流程里只需要一条连接的用例。
func commandCases() []rtmpCase {
	out := commandBasics()
	out = append(out, publishNameCases()...)
	out = append(out, publishArgCases()...)
	out = append(out, playCommandCases()...)
	return append(out, miscCommandCases()...)
}

// commandBasics 是 connect、createStream、deleteStream 的基本行为，以及命令顺序不对时的表现。
func commandBasics() []rtmpCase {
	return []rtmpCase{
		single("CM/createstream_before_connect", func(s *w.Session) {
			s.HandshakeSimple()
			s.SendCmd(0, w.CreateStreamCmd(2))
			s.Drain("createStream")
		}),
		setup("CM/connect_twice", func(s *w.Session) { s.Connect(w.DefaultApp) }),
		setup("CM/connect_other_app", func(s *w.Session) { s.Connect("another") }),
		setup("CM/createstream_twice", func(s *w.Session) {
			s.SendCmd(0, w.CreateStreamCmd(2))
			s.SendCmd(0, w.CreateStreamCmd(3))
			s.Drain("createStream")
		}),
		setup("CM/createstream_on_stream_one", func(s *w.Session) {
			s.SendCmd(1, w.CreateStreamCmd(2))
			s.Drain("createStream")
		}),
		setup("CM/deletestream_without_publish", func(s *w.Session) {
			s.SendCmd(1, w.DeleteStreamCmd(2, 1))
			s.Drain("deleteStream", untilStatus()...)
		}),
		setup("CM/deletestream_no_arguments", func(s *w.Session) {
			s.SendCmd(1, w.Command("deleteStream", 2))
			s.Drain("deleteStream", untilStatus()...)
		}),
		setup("CM/publish_ok_then_deletestream", func(s *w.Session) {
			s.SendCmd(0, w.CreateStreamCmd(2))
			publishAs(s, "cm_pub_ok")
			s.SendCmd(1, w.DeleteStreamCmd(4, 1))
			s.Drain("deleteStream", untilStatus()...)
		}),
		single("CM/publish_without_connect", func(s *w.Session) {
			s.HandshakeSimple()
			s.SendCmd(0, w.CreateStreamCmd(2))
			publishAs(s, "cm_no_connect")
		}),
		setup("CM/publish_without_createstream", func(s *w.Session) { publishAs(s, "cm_no_create") }),
	}
}

// publishNameCases 是流名的各种写法：空名、只有参数、带参数、mp4: 前缀、中文、超长、含斜杠。
func publishNameCases() []rtmpCase {
	names := []struct{ label, name string }{
		{"empty", ""},
		{"only_query", "?token=1"},
		{"with_query", "cm_q?token=1&a=b"},
		{"query_empty_value", "cm_q2?"},
		{"mp4_prefix", "mp4:cm0"},
		{"mp4_prefix_with_ext", "mp4:cm1.mp4"},
		{"flv_prefix", "flv:cm2"},
		{"colon_only", ":"},
		{"colon_head", ":cm3"},
		{"colon_tail", "cm4:"},
		{"two_colons", "a:b:c"},
		{"chinese", "直播间一"},
		{"with_slash", "cm5/sub"},
		{"leading_slash", "/cm6"},
		{"with_space", "cm 7"},
		{"percent", "cm%208"},
		{"dots", "cm9.m3u8"},
		{"long", strings.Repeat("n", longStreamNameLen)},
	}
	var out []rtmpCase
	for _, n := range names {
		out = append(out, setup("CM/publish_name_"+n.label, func(s *w.Session) {
			s.SendCmd(0, w.CreateStreamCmd(2))
			publishAs(s, n.name)
		}))
	}
	return out
}

// publishArgCases 是 publish 命令参数个数和类型不对的用例。
func publishArgCases() []rtmpCase {
	pub := func(name string, args ...[]byte) rtmpCase {
		return setup(name, func(s *w.Session) {
			s.SendCmd(1, w.Command("publish", 3, args...))
			s.Drain("publish", untilStatus()...)
			s.Drain("after")
		})
	}
	return []rtmpCase{
		pub("CM/publish_no_arguments_closes"),
		pub("CM/publish_only_null_closes", w.Null()),
		pub("CM/publish_name_number_closes", w.Null(), w.Num(5)),
		pub("CM/publish_name_boolean_closes", w.Null(), w.Bool(true)),
		pub("CM/publish_name_null_closes", w.Null(), w.Null()),
		pub("CM/publish_no_leading_null_name_is_type", w.Str("cm_nonull"), w.Str("live")),
		pub("CM/publish_no_type_argument_ok", w.Null(), w.Str("cm_notype")),
		pub("CM/publish_type_number_ignored", w.Null(), w.Str("cm_typenum"), w.Num(1)),
		pub("CM/publish_first_arg_object", w.Obj(), w.Str("cm_objarg"), w.Str("live")),
		pub("CM/publish_long_string_name_closes", w.Null(), w.LongStr("cm_longstr")),
	}
}

// playCommandCases 是 play、play2、pause、seek、onPlayCtrl 在没有对应媒体流时的回复。
func playCommandCases() []rtmpCase {
	play := func(name string, cmd []byte) rtmpCase {
		return setup(name, func(s *w.Session) {
			s.SendCmd(w.MediaStream, cmd)
			s.Drain("play", untilStatus()...)
		})
	}
	return []rtmpCase{
		play("CM/play_missing_stream", w.PlayCmd(2, "cm_missing")),
		play("CM/play_empty_name", w.PlayCmd(2, "")),
		play("CM/play_name_with_query", w.PlayCmd(2, "cm_missing?token=1")),
		play("CM/play_mp4_prefix", w.PlayCmd(2, "mp4:cm_missing")),
		play("CM/play_no_leading_null_name_is_type", w.Command("play", 2, w.Str("cm_nonull"), w.Str("x"))),
		play("CM/play_no_arguments_closes", w.Command("play", 2)),
		play("CM/play_name_number_closes", w.Command("play", 2, w.Null(), w.Num(1))),
		play("CM/play_extra_arguments", w.Command("play", 2, w.Null(), w.Str("cm_missing"), w.Num(-2), w.Num(5), w.Bool(true))),
		play("CM/play2_no_arguments", w.Command("play2", 2)),
		play("CM/play2_with_object", w.Command("play2", 2, w.Null(), w.Obj(w.P("streamName", w.Str("cm_missing"))))),
	}
}

// miscCommandCases 是 pause、seek、onPlayCtrl 和不认识的命令。
func miscCommandCases() []rtmpCase {
	reply := func(name string, cmd []byte, opts ...w.DrainOpt) rtmpCase {
		return setup(name, func(s *w.Session) {
			s.SendCmd(w.MediaStream, cmd)
			s.Drain("reply", opts...)
			s.Drain("after")
		})
	}
	ctrl := func(typ, speed float64) []byte {
		return w.Obj(w.P("ctrlType", w.Num(typ)), w.P("speed", w.Num(speed)))
	}
	return []rtmpCase{
		reply("CM/pause_true", w.Command("pause", 2, w.Null(), w.Bool(true))),
		reply("CM/pause_false", w.Command("pause", 2, w.Null(), w.Bool(false))),
		reply("CM/pause_no_arguments_closes", w.Command("pause", 2)),
		reply("CM/pause_not_boolean_closes", w.Command("pause", 2, w.Null(), w.Num(1))),
		reply("CM/pause_missing_bool_closes", w.Command("pause", 2, w.Null())),
		reply("CM/seek_number", w.Command("seek", 2, w.Null(), w.Num(1500))),
		reply("CM/seek_negative", w.Command("seek", 2, w.Null(), w.Num(-5))),
		reply("CM/seek_huge", w.Command("seek", 2, w.Null(), w.Num(math.MaxUint32+10))),
		reply("CM/seek_nan", w.Command("seek", 2, w.Null(), w.Num(math.NaN()))),
		reply("CM/seek_missing_number_closes", w.Command("seek", 2, w.Null())),
		reply("CM/seek_string_number_closes", w.Command("seek", 2, w.Null(), w.Str("1"))),
		reply("CM/onplayctrl_ok", w.Command("onPlayCtrl", 2, w.Null(), ctrl(1, 2))),
		reply("CM/onplayctrl_speed_missing_closes", w.Command("onPlayCtrl", 2, w.Null(), w.Obj(w.P("ctrlType", w.Num(1))))),
		reply("CM/onplayctrl_not_object_closes", w.Command("onPlayCtrl", 2, w.Null(), w.Num(1))),
		reply("CM/onplayctrl_no_object_closes", w.Command("onPlayCtrl", 2, w.Null())),
		reply("CM/unknown_command_ignored", w.Command("FCUnpublish", 2, w.Null(), w.Str("x"))),
		reply("CM/command_name_is_case_sensitive", w.Command("Publish", 2, w.Null(), w.Str("cm_case"), w.Str("live"))),
	}
}
