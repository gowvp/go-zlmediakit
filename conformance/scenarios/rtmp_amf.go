package scenarios

import (
	"math"
	"strconv"
	"strings"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// 解码边界：上游 test_amf 门禁用例规定的嵌套层数上限，以及 AMF 字符串长度字段能表示的最大值。
const (
	// amfDepthLimit 是服务端能解码的最大嵌套层数；多一层就被拒绝。
	amfDepthLimit = 64

	// amfMaxShortString 是 2 字节长度字段能表示的最长字符串。
	amfMaxShortString = 0xFFFF
)

// connectParams 返回 connect 命令的参数对象：app 与 tcUrl 之外再追加键值对。
func connectParams(extra ...w.Pair) []byte {
	return w.ConnectObj("live", "rtmp://127.0.0.1/live", extra...)
}

// connectRaw 发 connect 命令，参数部分由调用方给出原始字节；回复记成 connect 阶段。
func connectRaw(name string, params []byte, opts ...w.DrainOpt) rtmpCase {
	return afterHandshakeOnly(name, func(s *w.Session) {
		s.SendCmd(0, w.Cat(w.Str("connect"), w.Num(1), params))
		s.Drain("connect", opts...)
	})
}

// echo 把 v 放进 connect 参数的 objectEncoding：服务端把它原样编码后回在 _result 里，所以能看到它被解成了什么。
func echo(name string, v []byte) rtmpCase {
	return connectRaw(name, connectParams(w.P("objectEncoding", v)))
}

// dataMsg 发一条 AMF0 数据消息，再用探针确认连接是否还在。
func dataMsg(name string, payload []byte) rtmpCase {
	return afterHandshakeOnly(name, func(s *w.Session) {
		s.Send(w.Msg{Type: w.TypeData, Stream: 1, Payload: payload}, 4)
		s.Drain("data")
		probe(s, 2)
	})
}

// cmdRaw 发一条命令消息（类型和负载由调用方给出），再用探针确认连接状态。
func cmdRaw(name string, typ uint8, payload []byte) rtmpCase {
	return afterHandshakeOnly(name, func(s *w.Session) {
		s.Send(w.Msg{Type: typ, Payload: payload}, 3)
		s.Drain("cmd")
		probe(s, 9)
	})
}

// onMetaData 返回 onMetaData 数据消息的起始部分：字符串 onMetaData 加元数据值。
func onMetaData(value []byte) []byte { return w.Cat(w.Str("onMetaData"), value) }

// amfCases 汇总全部 AMF 解码用例。
func amfCases() []rtmpCase {
	out := amfEchoCases()
	out = append(out, amfRejectCases()...)
	out = append(out, amfDepthCases()...)
	out = append(out, amfConnectCases()...)
	out = append(out, amfCommandCases()...)
	out = append(out, amfDataCases()...)
	return append(out, amfAMF3Cases()...)
}

// amfEchoCases 是服务端能解、并会在 connect 回复里原样编码回来的各种值。
func amfEchoCases() []rtmpCase {
	bigString := strings.Repeat("a", amfMaxShortString)
	return []rtmpCase{
		echo("AM/echo_number", w.Num(3)),
		echo("AM/echo_number_negative_zero", w.Num(math.Copysign(0, -1))),
		echo("AM/echo_number_nan", w.Num(math.NaN())),
		echo("AM/echo_number_inf", w.Num(math.Inf(1))),
		echo("AM/echo_number_1e308", w.Num(1e308)),
		echo("AM/echo_boolean_true", w.Bool(true)),
		echo("AM/echo_boolean_false", w.Bool(false)),
		echo("AM/echo_boolean_other_byte", []byte{w.MarkerBoolean, 7}),
		echo("AM/echo_string", w.Str("hello")),
		echo("AM/echo_string_empty_becomes_null", w.Str("")),
		echo("AM/echo_string_unicode", w.Str("中文😀")),
		echo("AM/echo_string_invalid_utf8", w.Cat([]byte{w.MarkerString, 0, 2}, []byte{0xff, 0xfe})),
		echo("AM/echo_string_65535_bytes", w.Str(bigString)),
		echo("AM/echo_null", w.Null()),
		echo("AM/echo_undefined", w.Undef()),
		echo("AM/echo_object_keys_sorted", w.Obj(w.P("b", w.Num(1)), w.P("a", w.Num(2)), w.P("B", w.Num(3)))),
		echo("AM/echo_object_duplicate_key_first_wins", w.Obj(w.P("k", w.Num(1)), w.P("k", w.Num(2)))),
		echo("AM/echo_object_empty", w.Obj()),
		echo("AM/echo_object_nested", w.Obj(w.P("o", w.Obj(w.P("n", w.Null()))))),
		echo("AM/echo_ecma_array", w.ECMA(w.P("b", w.Bool(true)), w.P("a", w.Str("x")))),
		echo("AM/echo_ecma_count_larger_than_pairs", w.ECMACount(7, w.P("a", w.Num(1)))),
		echo("AM/echo_ecma_count_zero_with_pairs", w.ECMACount(0, w.P("a", w.Num(1)), w.P("b", w.Num(2)))),
		echo("AM/echo_strict_array", w.Strict(w.Num(1), w.Str("s"), w.Null(), w.Undef(), w.Bool(false))),
		echo("AM/echo_strict_array_empty", w.Strict()),
		echo("AM/echo_strict_array_nested_mixed", w.Strict(w.Obj(w.P("a", w.Strict(w.Num(1)))), w.ECMA(w.P("e", w.Null())))),
		connectRaw("AM/echo_missing_field", connectParams()),
	}
}

// amfRejectCases 是服务端不认识的 AMF 类型标记：解码失败，连接被断开，连控制消息都来不及发。
func amfRejectCases() []rtmpCase {
	markers := []struct {
		name string
		val  []byte
	}{
		{"movieclip_0x04", []byte{w.MarkerMovieClip}},
		{"reference_0x07", w.Ref(0)},
		{"object_end_0x09", []byte{w.MarkerObjectEnd}},
		{"date_0x0b", w.Date(1.7e12, 0)},
		{"long_string_0x0c", w.LongStr("long")},
		{"unsupported_0x0d", []byte{w.MarkerUnsupported}},
		{"recordset_0x0e", []byte{w.MarkerRecordSet}},
		{"xml_0x0f", []byte{w.MarkerXMLDocument, 0, 0, 0, 0}},
		{"typed_object_0x10", []byte{w.MarkerTypedObject, 0, 1, 'T', 0, 0, w.MarkerObjectEnd}},
		{"amf3_switch_0x11", []byte{w.MarkerSwitchAMF3, 0x01}},
		{"unknown_0x63", []byte{0x63}},
		{"unknown_0xff", []byte{0xff}},
	}
	var out []rtmpCase
	for _, m := range markers {
		out = append(out, echo("AM/reject_"+m.name, m.val))
	}
	return out
}

// amfDepthCases 复刻上游 test_amf 的嵌套深度检查：64 层放行、65 层拒绝，对象、ECMA 数组、严格数组各一遍；
// 同时用数据消息（和 test_amf 一样直接解码一个值）与 connect 参数（顶层对象占一层）两条路径验证。
func amfDepthCases() []rtmpCase {
	var out []rtmpCase
	for _, kind := range []string{"object", "ecma", "strict"} {
		for _, depth := range []int{amfDepthLimit, amfDepthLimit + 1} {
			label := kind + "_" + strconv.Itoa(depth)
			out = append(out, dataMsg("AM/depth_data_"+label, onMetaData(w.NestedX(kind, depth))))
			out = append(out, connectRaw("AM/depth_connect_"+label,
				connectParams(w.P("x", w.NestedX(kind, depth-1))), w.Summary()))
		}
	}
	return out
}

// amfConnectCases 是 connect 命令的参数缺失、类型不对、键名大小写等用例：
// 命令名和参数解码在发控制消息之前，对象取值在之后，所以有的情形会先收到三条控制消息再被断开。
func amfConnectCases() []rtmpCase {
	cmd := func(name string, args ...[]byte) rtmpCase {
		return connectRaw(name, w.Cat(args...))
	}
	return []rtmpCase{
		cmd("AM/connect_no_params_closes_silently"),
		cmd("AM/connect_params_number", w.Num(1)),
		cmd("AM/connect_params_null", w.Null()),
		cmd("AM/connect_params_strict_array", w.Strict(w.Str("a"))),
		cmd("AM/connect_params_ecma_array_accepted", w.ECMA(w.P("app", w.Str("live")), w.P("tcUrl", w.Str("rtmp://h/live")))),
		cmd("AM/connect_params_empty_object", w.Obj()),
		cmd("AM/connect_no_tcurl", w.Obj(w.P("app", w.Str("live")))),
		cmd("AM/connect_tcurl_number", w.Obj(w.P("app", w.Str("live")), w.P("tcUrl", w.Num(1)))),
		cmd("AM/connect_tcurl_empty_string_defaults", w.Obj(w.P("app", w.Str("live")), w.P("tcUrl", w.Str("")))),
		cmd("AM/connect_tcurl_with_query", w.Obj(w.P("app", w.Str("live")), w.P("tcUrl", w.Str("rtmp://h/live?token=1&a=b")))),
		cmd("AM/connect_tcurl_not_a_url", w.Obj(w.P("app", w.Str("live")), w.P("tcUrl", w.Str("%%%")))),
		cmd("AM/connect_no_app", w.Obj(w.P("tcUrl", w.Str("rtmp://h/live")))),
		cmd("AM/connect_app_number", w.Obj(w.P("app", w.Num(1)), w.P("tcUrl", w.Str("rtmp://h/live")))),
		cmd("AM/connect_app_empty", w.Obj(w.P("app", w.Str("")), w.P("tcUrl", w.Str("rtmp://h/live")))),
		cmd("AM/connect_app_chinese", w.Obj(w.P("app", w.Str("直播")), w.P("tcUrl", w.Str("rtmp://h/直播")))),
		cmd("AM/connect_key_case_sensitive", w.Obj(w.P("app", w.Str("live")), w.P("tcurl", w.Str("rtmp://h/live")))),
		cmd("AM/connect_extra_fields_ignored", w.Obj(w.P("app", w.Str("live")), w.P("tcUrl", w.Str("rtmp://h/live")),
			w.P("flashVer", w.Str("FMLE/3.0")), w.P("fpad", w.Bool(false)), w.P("capabilities", w.Num(15)))),
	}
}

// amfCommandCases 是命令名、事务 ID 和多余参数的用例。
func amfCommandCases() []rtmpCase {
	cs := func(name string, args ...[]byte) rtmpCase { return cmdRaw(name, w.TypeCmd, w.Cat(args...)) }
	return []rtmpCase{
		cs("AM/cmd_name_number_closes", w.Num(1)),
		cs("AM/cmd_name_boolean_closes", w.Bool(true)),
		cs("AM/cmd_name_null_closes", w.Null()),
		cs("AM/cmd_name_empty_string_ignored", w.Str(""), w.Num(1)),
		cs("AM/cmd_name_case_sensitive_ignored", w.Str("CreateStream"), w.Num(5), w.Null()),
		cs("AM/cmd_unknown_with_garbage_ignored", w.Str("releaseStream"), []byte{0xff, 0xff, 0xff}),
		cs("AM/cmd_unknown_no_txid_ignored", w.Str("FCPublish")),
		cs("AM/cmd_name_long_string_closes", w.LongStr("createStream"), w.Num(5)),
		cs("AM/cmd_createstream_no_txid_closes", w.Str("createStream")),
		cs("AM/cmd_createstream_txid_string_closes", w.Str("createStream"), w.Str("2")),
		cs("AM/cmd_createstream_txid_boolean_closes", w.Str("createStream"), w.Bool(true)),
		cs("AM/cmd_createstream_txid_null_closes", w.Str("createStream"), w.Null()),
		cs("AM/cmd_createstream_txid_zero", w.Str("createStream"), w.Num(0)),
		cs("AM/cmd_createstream_txid_negative", w.Str("createStream"), w.Num(-3)),
		cs("AM/cmd_createstream_txid_fraction", w.Str("createStream"), w.Num(1.5)),
		cs("AM/cmd_createstream_txid_nan", w.Str("createStream"), w.Num(math.NaN())),
		cs("AM/cmd_createstream_txid_huge", w.Str("createStream"), w.Num(1e300)),
		cs("AM/cmd_createstream_no_trailing_args", w.Str("createStream"), w.Num(7)),
		cs("AM/cmd_createstream_garbage_after_txid", w.Str("createStream"), w.Num(7), []byte{0xff, 0xff}),
		cs("AM/cmd_string_length_overflow_closes", w.StrLen(50, "createStream")),
		cs("AM/cmd_string_truncated_closes", []byte{w.MarkerString, 0}),
		cs("AM/cmd_number_truncated_closes", w.Str("createStream"), w.Num(1)[:5]),
		cs("AM/cmd_empty_payload_after_marker_closes", []byte{w.MarkerString}),
	}
}

// amfDataCases 是数据消息：@setDataFrame、onMetaData、前导数字、值的类型和嵌套，
// 数据消息没有回复，所以用后面的探针看连接有没有被断开。
func amfDataCases() []rtmpCase {
	meta := w.Obj(w.P("width", w.Num(1280)), w.P("height", w.Num(720)), w.P("duration", w.Num(0)))
	num := w.Num(0)
	return []rtmpCase{
		dataMsg("AM/data_setdataframe_ok", w.SetDataFrame(meta)),
		dataMsg("AM/data_setdataframe_at_onmetadata_ok", w.Cat(w.Str("@setDataFrame"), w.Str("@onMetaData"), meta)),
		dataMsg("AM/data_setdataframe_wrong_name_closes", w.Cat(w.Str("@setDataFrame"), w.Str("onFoo"), meta)),
		dataMsg("AM/data_setdataframe_no_name_closes", w.Str("@setDataFrame")),
		dataMsg("AM/data_setdataframe_number_name_closes", w.Cat(w.Str("@setDataFrame"), num)),
		dataMsg("AM/data_onmetadata_direct_ok", onMetaData(meta)),
		dataMsg("AM/data_onmetadata_missing_value_closes", w.Str("onMetaData")),
		dataMsg("AM/data_onmetadata_ecma", onMetaData(w.ECMA(w.P("a", w.Num(1))))),
		dataMsg("AM/data_onmetadata_strict_array", onMetaData(w.Strict(w.Num(1), w.Num(2)))),
		dataMsg("AM/data_onmetadata_string", onMetaData(w.Str("x"))),
		dataMsg("AM/data_onmetadata_date_closes", onMetaData(w.Date(1, 0))),
		dataMsg("AM/data_unknown_notify_ok", w.Cat(w.Str("onTextData"), meta)),
		dataMsg("AM/data_empty_name_ok", w.Cat(w.Str(""), meta)),
		dataMsg("AM/data_leading_numbers_0", onMetaData(meta)),
		dataMsg("AM/data_leading_numbers_1", w.Cat(num, onMetaData(meta))),
		dataMsg("AM/data_leading_numbers_2", w.Cat(num, num, onMetaData(meta))),
		dataMsg("AM/data_leading_numbers_3_closes", w.Cat(num, num, num, onMetaData(meta))),
		dataMsg("AM/data_leading_numbers_then_setdataframe", w.Cat(num, num, w.SetDataFrame(meta))),
		dataMsg("AM/data_only_two_numbers_ok", w.Cat(num, num)),
		dataMsg("AM/data_leading_strict_array_closes", w.Cat(w.Strict(w.Null()), onMetaData(meta))),
		dataMsg("AM/data_leading_boolean_closes", w.Cat(w.Bool(true), onMetaData(meta))),
		dataMsg("AM/data_leading_null_closes", w.Cat(w.Null(), onMetaData(meta))),
		dataMsg("AM/data_metadata_truncated_object_closes", onMetaData(w.Obj(w.P("a", w.Num(1)))[:8])),
	}
}

// amfAMF3Cases 是 AMF3 相关的用例：命令里用 0x11 切换到 AMF3、AMF3 命令消息（类型 17）和数据消息（类型 15）
// 从第 4 个字节开始解码、AMF3 模式下各种值的支持范围。
func amfAMF3Cases() []rtmpCase {
	meta := w.Obj(w.P("width", w.Num(1280)), w.P("height", w.Num(720)))
	amf3Name := func(n string) []byte { return w.Cat([]byte{w.MarkerSwitchAMF3}, w.AMF3Str(n)) }
	meta3 := func(v ...byte) []byte { return w.Cat(amf3Name("onMetaData"), v) }
	return []rtmpCase{
		cmdRaw("AM/amf3_switch_command_createstream", w.TypeCmd, w.Cat(amf3Name("createStream"), w.Num(2), w.Null())),
		cmdRaw("AM/amf3_switch_command_unknown_ignored", w.TypeCmd, w.Cat(amf3Name("releaseStream"), w.Num(2))),
		cmdRaw("AM/amf3_switch_long_name_u29_two_bytes", w.TypeCmd, w.Cat(amf3Name(strings.Repeat("n", 200)), w.Num(2))),
		cmdRaw("AM/amf3_switch_wrong_marker_closes", w.TypeCmd, []byte{w.MarkerSwitchAMF3, 0x01}),
		cmdRaw("AM/amf3_switch_truncated_u29_closes", w.TypeCmd, []byte{w.MarkerSwitchAMF3, 0x06, 0x80}),
		cmdRaw("AM/amf3_switch_length_overflow_closes", w.TypeCmd, []byte{w.MarkerSwitchAMF3, 0x06, 0x7f, 'a'}),
		cmdRaw("AM/cmd3_type17_skips_first_three_bytes", w.TypeCmdAMF3, w.Cat([]byte{9, 9, 9}, w.CreateStreamCmd(2))),
		cmdRaw("AM/cmd3_type17_standard_layout", w.TypeCmdAMF3, w.Cat([]byte{0}, w.CreateStreamCmd(2))),
		cmdRaw("AM/cmd3_type17_too_short_closes", w.TypeCmdAMF3, []byte{0, 1}),
		dataMsg("AM/amf3_data_null_ok", meta3(0x01)),
		dataMsg("AM/amf3_data_undefined_ok", meta3(0x00)),
		dataMsg("AM/amf3_data_false_true_ok", meta3(0x02)),
		dataMsg("AM/amf3_data_integer_ok", meta3(0x04, 0x81, 0x00)),
		dataMsg("AM/amf3_data_string_ok", meta3(0x06, 0x05, 'a', 'b')),
		dataMsg("AM/amf3_data_double_closes", meta3(0x05, 0, 0, 0, 0, 0, 0, 0, 0)),
		dataMsg("AM/amf3_data_object_closes", meta3(0x0a, 0x0b, 0x01, 0x01)),
		dataMsg("AM/amf3_data_array_closes", meta3(0x09, 0x01, 0x01)),
		dataMsg("AM/amf3_data_date_closes", meta3(0x08, 0x01, 0, 0, 0, 0, 0, 0, 0, 0)),
		dataMsg("AM/amf3_data_xml_closes", meta3(0x07, 0x01)),
		cmdRaw("AM/data3_type15_skips_first_three_bytes", w.TypeDataAMF3, w.Cat([]byte{9, 9, 9}, w.SetDataFrame(meta))),
	}
}
