package shell

import (
	"bytes"
	"io"
	"log/slog"
	"net"

	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/version"
)

const (
	// readBufSize 是每次最多读多少字节。一次读到的数据算一个「请求」参与大小上限的判断，
	// 取得比常见的上限（默认 1024）大得多，这样客户端一次写出的内容不会被拆开后得到不同的判断。
	readBufSize = 64 << 10

	// resetSeq 是终端的复位序列：取消所有显示属性（包括隐藏输入）。登录各阶段的提示都以它开头。
	resetSeq = "\x1b[0m"

	// hideSeq 让终端不再回显后面输入的内容，输入密码时用。
	hideSeq = "\x1b[8m"

	// rule 是欢迎语上下的分隔线。
	rule = "-----------------------------------------\r\n"

	// lineEnd 是命令行的行结束符：只有完整的回车加换行才算一行结束。
	lineEnd = "\r\n"

	// ctrlC 是 telnet 客户端按 Ctrl+C 时发出的字节：IAC IP IAC。官方版只比较这三个字节。
	ctrlC = "\xff\xf4\xff"

	// byeText 是收到 Ctrl+C 时的告别语，发完就断开。
	byeText = "\x1b[0m\r\n\tBye bye!\r\n"
)

// stage 是会话的登录阶段。
type stage int

const (
	stageUser     stage = iota // 等输入用户名
	stagePassword              // 等输入密码（校验失败也停在这一步，重新输入）
	stageShell                 // 已登录，输入的是命令
)

// session 是一条 Shell 连接的状态。除了校验结果由后台 goroutine 通过 auth 通道送回来之外，
// 所有状态只在 run 所在的 goroutine 里访问，不需要加锁。
type session struct {
	srv   *Server
	conn  *netx.Conn
	peer  hook.Session
	stage stage
	user  string
	buf   []byte // 还没凑成完整一行的输入

	auth chan string   // 登录校验的结果：空串放行，否则是失败原因
	done chan struct{} // 会话结束时关闭，通知后台 goroutine 不要再等了
}

// newSession 为一条连接创建会话，登录校验用到的对端地址从连接上取。
func newSession(srv *Server, c *netx.Conn) *session {
	peer := hook.Session{ID: c.ID}
	if a, ok := c.RemoteAddr().(*net.TCPAddr); ok {
		peer.IP, peer.Port = a.IP.String(), a.Port
	}
	return &session{
		srv:  srv,
		conn: c,
		peer: peer,
		auth: make(chan string),
		done: make(chan struct{}),
	}
}

// run 跑完一条会话：先发登录提示，然后同时等收到的数据和登录校验的结果，直到任何一方要求结束。
// 收数据放在单独的 goroutine 里，这样校验还没回来的时候也能继续收客户端提前敲进来的内容，行为和官方版一致。
// 空闲太久、对端断开、被踢或服务关闭都会让连接的读取出错或通道关闭，从而结束会话。
func (s *session) run() {
	defer close(s.done)
	if !s.send(resetSeq + version.ServerName() + " login: ") {
		return
	}
	chunks := s.readChunks()
	for {
		select {
		case chunk, ok := <-chunks:
			if !ok || !s.onData(chunk) {
				return
			}
		case errText := <-s.auth:
			if !s.onAuthResult(errText) {
				return
			}
		case <-s.srv.ctx.Done():
			return
		}
	}
}

// readChunks 在后台不停地读连接，把每次读到的数据送进通道；读出错（对端断开、空闲超时、连接被关闭）时关闭通道。
func (s *session) readChunks() <-chan []byte {
	ch := make(chan []byte)
	go func() {
		defer close(ch)
		buf := make([]byte, readBufSize)
		for {
			n, err := s.conn.Read(buf)
			if n > 0 {
				select {
				case ch <- bytes.Clone(buf[:n]):
				case <-s.done:
					return
				}
			}
			if err != nil {
				slog.Debug("Shell 会话读取结束", "id", s.conn.ID, "err", err)
				return
			}
		}
	}()
	return ch
}

// onData 处理收到的一段数据，返回 false 表示要断开连接。顺序和官方版一致：
// 先检查大小上限（这一段加上还没处理的残留不能到达 shell.maxReqSize，到了就不回话直接断开），
// 再检查 Ctrl+C（告别后断开），最后把凑够的完整行（以回车加换行结尾）逐行交给 onLine。
func (s *session) onData(chunk []byte) bool {
	if uint64(len(s.buf)+len(chunk)) >= s.srv.maxReqSize() {
		slog.Debug("Shell 会话请求过大，断开", "id", s.conn.ID)
		return false
	}
	s.buf = append(s.buf, chunk...)
	if bytes.Contains(s.buf, []byte(ctrlC)) {
		s.send(byeText)
		return false
	}
	for {
		line, rest, found := bytes.Cut(s.buf, []byte(lineEnd))
		if !found {
			return true
		}
		line = bytes.Clone(line)
		s.buf = bytes.Clone(rest)
		if !s.onLine(string(line)) {
			return false
		}
	}
}

// onLine 按登录阶段处理一行输入：用户名、密码，或者命令。
func (s *session) onLine(line string) bool {
	switch s.stage {
	case stageUser:
		s.user = line
		s.stage = stagePassword
		return s.send("Password: " + hideSeq)
	case stagePassword:
		return s.onPassword(line)
	default:
		return s.onCommand(line)
	}
}

// onPassword 校验密码。没配置登录回调时立刻放行；配置了就放到后台并发发 Hook，结果回来前会话照常收数据。
func (s *session) onPassword(passwd string) bool {
	auth := s.srv.opts.Auth
	if auth == nil || !auth.ShellLoginEnabled() {
		return s.onAuthResult("")
	}
	go func() {
		errText := auth.ShellLogin(s.srv.ctx, s.peer, s.user, passwd)
		select {
		case s.auth <- errText:
		case <-s.done:
		}
	}()
	return true
}

// onAuthResult 处理登录校验的结果：失败就提示原因并让客户端重新输入密码（阶段不变，也不会因为晚到的失败把已登录的会话踢回去），
// 成功就进入命令阶段并打欢迎语。
func (s *session) onAuthResult(errText string) bool {
	name := version.ServerName()
	if errText != "" {
		return s.send(resetSeq + "Auth failed(" + errText + "), please try again.\r\n" + s.user + "@" + name + "'s password: " + hideSeq)
	}
	s.stage = stageShell
	return s.send(resetSeq + rule + "欢迎来到" + name + ", 你可输入\"help\"查看帮助.\r\n" + rule + s.prompt())
}

// onCommand 执行一行命令：先发命令的输出，再发提示符；命令要求退出时直接断开，不再发提示符。
func (s *session) onCommand(line string) bool {
	out, keep := s.execute(line)
	if !keep {
		return false
	}
	if out != "" && !s.send(out) {
		return false
	}
	return s.send(s.prompt())
}

// prompt 返回命令提示符「用户名@服务器名# 」。
func (s *session) prompt() string {
	return s.user + "@" + version.ServerName() + "# "
}

// send 给客户端发一段文字，发送失败（对端已断开或写超时）返回 false。
func (s *session) send(text string) bool {
	if _, err := io.WriteString(s.conn, text); err != nil {
		slog.Debug("Shell 会话发送失败", "id", s.conn.ID, "err", err)
		return false
	}
	return true
}
