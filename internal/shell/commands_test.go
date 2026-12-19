package shell

import (
	"slices"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// helpListing 是 help 命令的完整输出：命令按名字排序，名字补空格对齐。
	helpListing = "  clear  清空屏幕输出\n  exit   退出shell\n  help   打印帮助信息\n  media  媒体源相关操作.\n  quit   退出shell\n"

	// mediaHelp 是 media -h 的完整输出：自带的 -h 在最前，后面是 media 的各个选项。
	mediaHelp = "  -h  --help    无参  默认:null  选填  打印此信息\n" +
		"  -k  --kick    无参  默认:null  选填  踢出媒体源\n" +
		"  -l  --list    无参  默认:null  选填  列出媒体源\n" +
		"  -S  --schema  有参  默认:null  选填  协议筛选\n" +
		"  -v  --vhost   有参  默认:null  选填  虚拟主机筛选\n" +
		"  -a  --app     有参  默认:null  选填  应用名筛选\n" +
		"  -s  --stream  有参  默认:null  选填  流id筛选\n"
)

// newExecSession 返回一个能直接执行命令的会话：只带服务和媒体注册表，不需要真实连接。
func newExecSession(t *testing.T, reg *media.Registry) *session {
	t.Helper()
	return &session{srv: newTestServer(t, Options{Media: reg}), user: "admin"}
}

// stubOrigin 是流的来源桩：被关闭时把 closed 通道关掉，测试靠它知道哪些流被踢了。
type stubOrigin struct{ closed chan struct{} }

// Type 返回来源类型：这里用不到，给「未知」。
func (*stubOrigin) Type() media.OriginType { return media.OriginUnknown }

// URL 返回空串，表示用流自己的地址。
func (*stubOrigin) URL() string { return "" }

// Sock 返回 nil：桩没有真实连接。
func (*stubOrigin) Sock() *media.SockInfo { return nil }

// Close 记下流被关闭了（只记第一次），返回成功。
func (o *stubOrigin) Close() bool {
	select {
	case <-o.closed:
	default:
		close(o.closed)
	}
	return true
}

// addSource 往注册表登记一路 schema://__defaultVhost__/app/stream 的流，返回它的来源桩。
func addSource(t *testing.T, reg *media.Registry, schema, app, stream string) *stubOrigin {
	t.Helper()
	src := media.NewSource(schema, media.MediaTuple{App: app, Stream: stream}, false, nil)
	origin := &stubOrigin{closed: make(chan struct{})}
	src.SetOrigin(origin)
	if err := reg.Register(src); err != nil {
		t.Fatal(err)
	}
	return origin
}

// execKeep 执行一行命令，要求连接保持不断，返回命令的输出。
func execKeep(t *testing.T, s *session, line string) string {
	t.Helper()
	out, keep := s.execute(line)
	if !keep {
		t.Fatalf("execute(%q) 不应该断开连接", line)
	}
	return out
}

// TestExecute_outputs 各种命令行的输出和是否保持连接：空行、未知命令、内置命令、选项错误、NUL 截断，以及没有媒体源时的 media。
func TestExecute_outputs(t *testing.T) {
	s := newExecSession(t, media.NewRegistry(nil))
	cases := []struct {
		name, line, out string
		keep            bool
	}{
		{"空行", "", "", true},
		{"只有空白", "  \t \r\n ", "", true},
		{"未知命令", "nope", "  未识别的命令\"nope\",输入 \"help\" 获取帮助.\r\n", true},
		{"clear", "clear", clearScreenSeq, true},
		{"NUL 之后的内容被忽略", "clear\x00help", clearScreenSeq, true},
		{"exit 断开连接", "exit", "", false},
		{"quit 断开连接", "quit", "", false},
		{"help 列出全部命令", "help", helpListing, true},
		{"media -h 列出选项", "media -h", mediaHelp + "\r\n", true},
		{"选项错误", "exit -x", errUnknownOptText + "\r\n", true},
		{"没有媒体源时 media -l 不输出", "media -l", "", true},
		{"media 不带动作什么也不做", "media -S rtmp", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if out, keep := s.execute(tc.line); out != tc.out || keep != tc.keep {
				t.Errorf("execute(%q) = %q, %v，期望 %q, %v", tc.line, out, keep, tc.out, tc.keep)
			}
		})
	}
}

// TestExecute_mediaList media -l 按协议、应用、流 id 筛选后逐行列出地址（行首一个制表符，以 CRLF 结尾）。
func TestExecute_mediaList(t *testing.T) {
	reg := media.NewRegistry(nil)
	addSource(t, reg, "rtmp", "live", "a")
	addSource(t, reg, "rtsp", "live", "b")
	addSource(t, reg, "rtmp", "other", "c")
	s := newExecSession(t, reg)
	cases := []struct{ line, want string }{
		{"media -l -S rtsp", "\trtsp://__defaultVhost__/live/b\r\n"},
		{"media -l -a other", "\trtmp://__defaultVhost__/other/c\r\n"},
		{"media --list --stream=a", "\trtmp://__defaultVhost__/live/a\r\n"},
		{"media -l -S rtmp -a live", "\trtmp://__defaultVhost__/live/a\r\n"},
		{"media -l -s nobody", ""},
	}
	for _, tc := range cases {
		if out := execKeep(t, s, tc.line); out != tc.want {
			t.Errorf("execute(%q) = %q，期望 %q", tc.line, out, tc.want)
		}
	}
	out := execKeep(t, s, "media -l")
	lines := strings.SplitAfter(out, "\r\n")
	slices.Sort(lines)
	if got := strings.Join(lines, ""); got != "\trtmp://__defaultVhost__/live/a\r\n\trtmp://__defaultVhost__/other/c\r\n\trtsp://__defaultVhost__/live/b\r\n" {
		t.Errorf("不筛选时应该列出全部三路流，得到 %q", out)
	}
}

// TestExecute_mediaKick media -k 只关闭筛选出来的流，命令本身不输出；-l 和 -k 同时给只列出、不关闭。
func TestExecute_mediaKick(t *testing.T) {
	reg := media.NewRegistry(nil)
	a := addSource(t, reg, "rtmp", "live", "a")
	b := addSource(t, reg, "rtsp", "live", "b")
	c := addSource(t, reg, "rtmp", "other", "c")
	s := newExecSession(t, reg)
	if out := execKeep(t, s, "media -l -k -S rtmp"); out == "" {
		t.Error("-l 和 -k 同时给应该列出流")
	}
	for _, o := range []*stubOrigin{a, b, c} {
		assertOpen(t, o)
	}
	if out, keep := s.execute("media -k -S rtmp"); out != "" || !keep {
		t.Errorf("-k 不应该有输出: %q, %v", out, keep)
	}
	waitClosed(t, a)
	waitClosed(t, c)
	assertOpen(t, b)
}

// waitClosed 等一路流被关闭，超过 testWait 判失败。
func waitClosed(t *testing.T, o *stubOrigin) {
	t.Helper()
	waitFor(t, "流被关闭", func() bool {
		select {
		case <-o.closed:
			return true
		default:
			return false
		}
	})
}

// assertOpen 断言一路流此刻没有被关闭。
func assertOpen(t *testing.T, o *stubOrigin) {
	t.Helper()
	select {
	case <-o.closed:
		t.Error("流不应该被关闭")
	default:
	}
}
