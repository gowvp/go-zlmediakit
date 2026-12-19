package shell

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net"
	"strconv"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/loadgroup"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/netx"
)

const (
	// defaultMaxReqSize 是没有配置对象时单次请求的大小上限，和 config.ini 里 shell.maxReqSize 的默认值一致。
	defaultMaxReqSize = 1024

	// keyMaxReqSize 是单次请求大小上限的配置键。
	keyMaxReqSize = "shell.maxReqSize"

	// sessionKind 是 Shell 连接在会话列表（getAllSession）里的类型名。
	sessionKind = "mediakit::ShellSession"

	// defaultIdleTimeout 是会话空闲多久后被断开：官方版固定是 5 分钟，不能配置。
	defaultIdleTimeout = 300 * time.Second
)

// Auth 是 Shell 登录鉴权接口。
type Auth interface {
	ShellLoginEnabled() bool
	ShellLogin(ctx context.Context, s hook.Session, user, passwd string) string
}

// Options 是 Shell 服务启动所需的依赖项。
type Options struct {
	Config   *config.Config
	Auth     Auth
	Media    *media.Registry
	Sessions *netx.Registry
	Groups   *loadgroup.Pool

	// IdleTimeout 是会话的空闲时长，零值表示用官方版的 5 分钟；只有测试会改它，让空闲断开不用真等五分钟。
	IdleTimeout time.Duration
}

// idleTimeout 返回会话的空闲时长：没指定（零值）时用官方版的 5 分钟。
func (o Options) idleTimeout() time.Duration { return cmp.Or(o.IdleTimeout, defaultIdleTimeout) }

// Server 是 Telnet 调试命令行服务。
type Server struct {
	opts   Options
	ctx    context.Context
	cancel context.CancelFunc
	cmds   []command
	tcpSrv *netx.TCPServer
}

// NewServer 创建 Shell 服务。
func NewServer(ctx context.Context, opts Options) *Server {
	sctx, cancel := context.WithCancel(ctx)
	s := &Server{
		opts:   opts,
		ctx:    sctx,
		cancel: cancel,
		cmds:   builtinCommands(),
	}
	tcpOpts := netx.TCPOptions{
		Kind:        sessionKind,
		IdleTimeout: opts.idleTimeout(),
		Groups:      opts.Groups,
	}
	s.tcpSrv = netx.NewTCPServer(opts.Sessions, tcpOpts, func(conn *netx.Conn) {
		sess := newSession(s, conn)
		sess.run()
	})
	return s
}

// Start 监听指定地址并在后台提供服务；监听失败（比如端口被占用）直接返回错误，由调用方决定怎么处理。
func (s *Server) Start(ip string, port int) error {
	ln, err := net.Listen("tcp", net.JoinHostPort(ip, strconv.Itoa(port)))
	if err != nil {
		return err
	}
	go s.serve(ln)
	return nil
}

// serve 在监听器上接受连接直到服务关闭；监听器出现不可恢复的错误时记一条错误日志再退出，
// 这样端口还在但已经没人接受连接的状况有据可查，而不是悄悄停掉。
// 服务在 serve 开始之前就已经关闭（Start 之后马上 Close）时，监听器还没有交给服务管理，Close 关不到它，
// 所以这里替它关掉，避免端口一直被占着；这种情况是正常的关闭，不记错误日志。
func (s *Server) serve(ln net.Listener) {
	err := s.tcpSrv.Serve(ln)
	switch {
	case errors.Is(err, net.ErrClosed):
		_ = ln.Close() // 尽力清理：服务已经关闭，这个监听器没人管了
	case err != nil:
		slog.Error("Shell 服务异常退出", "addr", ln.Addr().String(), "err", err)
	}
}

// Close 关闭服务及所有连接。
func (s *Server) Close() error {
	s.cancel()
	return s.tcpSrv.Close()
}

// lookup 按照命令名查找内置命令。
func (s *Server) lookup(name string) *command {
	for i := range s.cmds {
		if s.cmds[i].name == name {
			return &s.cmds[i]
		}
	}
	return nil
}

// maxReqSize 获取单次请求缓冲字节数上限。
func (s *Server) maxReqSize() uint64 {
	if s.opts.Config == nil {
		return defaultMaxReqSize
	}
	return uint64(s.opts.Config.Snapshot().Uint32(keyMaxReqSize))
}
