package conformance

import (
	"strings"

	"github.com/gowvp/go-zlmediakit/conformance/scenarios/shellwire"
)

// shellSteps 把若干步接成一条脚本，省得每条用例都写切片字面量。
func shellSteps(groups ...[]shellwire.Step) []shellwire.Step {
	var out []shellwire.Step
	for _, g := range groups {
		out = append(out, g...)
	}
	return out
}

// shellBannerOnly 是只等登录横幅的开头一步。
func shellBannerOnly() []shellwire.Step {
	return []shellwire.Step{{Until: shellBanner}}
}

// shellSend 返回「写出 data 后观察一个安静窗口」的一步：用来写不成行的片段，或确认服务端不该有回应。
func shellSend(data string) shellwire.Step {
	return shellwire.Step{Send: data, Quiet: true}
}

// shellSendClose 返回「写出 data 后等服务端关闭连接」的一步。
func shellSendClose(data string) shellwire.Step {
	return shellwire.Step{Send: data, Close: true}
}

// shellSessionCases 是登录流程、命令、选项解析、分行和 Ctrl+C 的用例。
func shellSessionCases() []shellCase {
	cases := shellLoginCases()
	cases = append(cases, shellCommandCases()...)
	cases = append(cases, shellOptionCases()...)
	cases = append(cases, shellLineCases()...)
	return append(cases, shellCtrlCCases()...)
}

// shellLoginCases 是登录阶段的用例：没有 Hook 接收器时任何账号都能登录。
func shellLoginCases() []shellCase {
	return []shellCase{
		{"banner_and_login", shellLogin()},
		{"login_empty_credentials", shellSteps(shellBannerOnly(), []shellwire.Step{
			{Send: "\r\n", Until: shellPasswordMark}, {Send: "\r\n", Until: shellPromptMark},
		})},
		{"login_unusual_user_name", shellSteps(shellBannerOnly(), []shellwire.Step{
			{Send: "a b@c中文\r\n", Until: shellPasswordMark}, {Send: "pw\r\n", Until: shellPromptMark},
		})},
		{"login_input_in_pieces", shellSteps(shellBannerOnly(), []shellwire.Step{
			shellSend("ad"), shellSend("min\r"),
			{Send: "\n", Until: shellPasswordMark},
			shellSend("sec"),
			{Send: "ret\r\n", Until: shellPromptMark},
		})},
		{"login_blank_line_is_user_name", shellSteps(shellBannerOnly(), []shellwire.Step{
			{Send: "   \r\n", Until: shellPasswordMark}, {Send: "pw\r\n", Until: shellPromptMark},
		})},
	}
}

// shellCommandCases 是内置命令（help、clear、exit、quit）和未知命令的用例。
func shellCommandCases() []shellCase {
	return []shellCase{
		{"help_listing", shellAfterLogin(shellCmd("help"))},
		{"help_option_text", shellAfterLogin(shellCmds("help -h", "help --help", "exit -h", "quit --help", "clear -h")...)},
		{"media_help_text", shellAfterLogin(shellCmds("media -h", "media --help", "media --he")...)},
		{"clear_screen", shellAfterLogin(shellCmds("clear", "clear extra args")...)},
		{"exit_closes", shellAfterLogin(shellSendClose("exit\r\n"))},
		{"quit_closes", shellAfterLogin(shellSendClose("quit\r\n"))},
		{"exit_ignores_extra_args", shellAfterLogin(shellSendClose("exit now\r\n"))},
		{"exit_bad_option_stays_open", shellAfterLogin(shellCmds("exit -x", "help")...)},
		{"unknown_command", shellAfterLogin(shellCmds("foo", "FOO bar", "Help", "-l", "media2", "中文命令")...)},
		{"blank_lines", shellAfterLogin(shellCmds("", "   ", "\t \t")...)},
		{"leading_whitespace_before_command", shellAfterLogin(shellCmds("   help", "\thelp", "help   ")...)},
	}
}

// shellOptionCases 是命令选项解析的用例：缩写、成簇的短选项、--、缺参数、多余参数、重复选项。
func shellOptionCases() []shellCase {
	return []shellCase{
		{"option_errors", shellAfterLogin(shellCmds(
			"media -x", "media -S", "media --s", "media --list=x", "media --bogus", "media -lx",
			"media -h -x", "media -x -h", "help -z", "media --", "media -")...)},
		{"option_forms_without_media", shellAfterLogin(shellCmds(
			"media -l", "media --li", "media -lk", "media -- -l", "media foo -l",
			"media -S rtmp -S rtsp", "media -a -l", "media -vSa x y", "media  -l   -k")...)},
		{"option_help_combined_with_others", shellAfterLogin(shellCmds("media -l -h", "media -h -l")...)},
		{"option_help_with_value", shellAfterLogin(shellCmds("media --help=1", "media --he=1", "help --help=x", "media -h=1")...)},
		{"option_abbreviations", shellAfterLogin(shellCmds(
			"media --h", "media --he", "media --k", "media --l", "media --sc x", "media --st x", "media --v x", "media --a x")...)},
	}
}

// shellLineCases 是分行规则的用例：只认 CRLF，不成行的数据留在缓冲里，一次到达的多行依次执行。
func shellLineCases() []shellCase {
	return []shellCase{
		{"lf_only_stays_buffered", shellAfterLogin(shellSend("help\n"), shellCmd(""))},
		{"cr_only_stays_buffered", shellAfterLogin(shellSend("help\r"), shellwire.Step{Send: "\n", Until: shellPromptMark})},
		{"command_in_pieces", shellAfterLogin(shellSend("he"), shellwire.Step{Send: "lp\r\n", Until: shellPromptMark})},
		{"lf_inside_line_splits_arguments", shellAfterLogin(shellCmd("foo\nbar"), shellCmd("help\n-h"))},
		{"pipelined_commands", shellAfterLogin(shellSend("help\r\nfoo\r\nclear\r\n"))},
		{"pipelined_blank_lines", shellAfterLogin(shellSend("\r\n\r\n\r\n"))},
		{"pipelined_login_and_commands", shellSteps(shellBannerOnly(), []shellwire.Step{shellSend("admin\r\nsecret\r\nhelp\r\n")})},
	}
}

// shellCtrlCCases 是 Ctrl+C 的用例：缓冲里出现 FF F4 FF 就回再见并断开，不管它出现在哪、有没有跟别的字节。
func shellCtrlCCases() []shellCase {
	return []shellCase{
		{"ctrl_c_three_bytes", shellAfterLogin(shellSendClose("\xff\xf4\xff"))},
		{"ctrl_c_five_bytes", shellAfterLogin(shellSendClose("\xff\xf4\xff\xfd\x06"))},
		{"ctrl_c_split_across_writes", shellAfterLogin(shellSend("\xff\xf4"), shellSendClose("\xff"))},
		{"ctrl_c_discards_pending_commands", shellAfterLogin(shellSendClose("help\r\n\xff\xf4\xff"))},
		{"ctrl_c_inside_line", shellAfterLogin(shellSendClose("ab\xff\xf4\xffcd"))},
		{"ctrl_c_at_login_prompt", shellSteps(shellBannerOnly(), []shellwire.Step{shellSendClose("\xff\xf4\xff")})},
		{"ctrl_c_at_password_prompt", shellSteps(shellBannerOnly(), []shellwire.Step{
			{Send: "admin\r\n", Until: shellPasswordMark}, shellSendClose("\xff\xf4\xff"),
		})},
	}
}

// shellLimitCases 是 shell.maxReqSize=64 时的用例：单次收到的数据加上缓冲里没成行的残留，达到 64 字节就断开。
func shellLimitCases() []shellCase {
	a := func(n int) string { return strings.Repeat("a", n) }
	return []shellCase{
		{"chunk_just_below_limit", shellAfterLogin(shellCmd(a(shellLimit - 3)))},
		{"chunk_at_limit", shellAfterLogin(shellSendClose(a(shellLimit-2) + "\r\n"))},
		{"chunk_above_limit", shellAfterLogin(shellSendClose(a(shellLimit*2) + "\r\n"))},
		{"many_short_lines_in_one_chunk", shellAfterLogin(shellSendClose(strings.Repeat("a\r\n", shellLimit/3+1)))},
		{"leftover_plus_chunk_below_limit", shellAfterLogin(shellSend(a(40)), shellCmd(a(shellLimit-40-3)))},
		{"leftover_plus_chunk_at_limit", shellAfterLogin(shellSend(a(40)), shellSendClose(a(shellLimit-40-2)+"\r\n"))},
		{"leftover_is_cleared_after_a_line", shellAfterLogin(shellCmd(a(40)), shellCmd(a(40)))},
		{"limit_at_login_prompt", shellSteps(shellBannerOnly(), []shellwire.Step{shellSendClose(a(shellLimit))})},
		{"limit_at_password_prompt", shellSteps(shellBannerOnly(), []shellwire.Step{
			{Send: "admin\r\n", Until: shellPasswordMark}, shellSendClose(a(shellLimit)),
		})},
	}
}

// shellMediaCases 是 media 命令列出和筛选的用例；服务里有 rtp 应用下的 shellx、shelly 两路流。
func shellMediaCases() []shellCase {
	return []shellCase{
		{"list_all", shellAfterLogin(shellCmds("media -l", "media --list")...)},
		{"list_filter_schema", shellAfterLogin(shellCmds("media -l -S rtmp", "media -l -S hls", "media -l --schema=fmp4", "media -l -Srtsp")...)},
		{"list_filter_vhost_app_stream", shellAfterLogin(shellCmds(
			"media -l -v __defaultVhost__", "media -l -v other", "media -l -a rtp", "media -l -a live",
			"media -l -s shellx", "media -l -s nomatch", "media -l -a rtp -s shelly", "media -l -S ts -a rtp -s shellx")...)},
		{"list_wins_over_kick", shellAfterLogin(shellCmds("media -l -k -s shellx", "media -k -l -s shellx", "media -l -s shellx")...)},
		{"no_action_prints_nothing", shellAfterLogin(shellCmds("media", "media -S rtmp", "media -a rtp -s shellx")...)},
		{"first_duplicate_filter_wins", shellAfterLogin(shellCmds("media -l -s shellx -s shelly", "media -l -s shelly -s shellx")...)},
	}
}
