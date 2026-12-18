package harness

import (
	"context"
	"net"
	"strconv"
	"testing"
)

// inProcessServer 是跑在测试进程里的 Go 服务在测试台里的样子：只有 HTTP 端口和密钥，
// 没有子进程、容器和工作目录，所以不能取远端文件。
type inProcessServer struct {
	ports  Ports
	secret string
}

// NewInProcessServer 把测试进程里已经监听的 HTTP 服务包成 Server，供 NewCaseWithServer 使用。
// 这样模块自己的测试能用官方版录下的金样回放进程内的服务，不必等 MediaServer 入口完成。
func NewInProcessServer(httpPort int, secret string) Server {
	return NewInProcessServerWithPorts(Ports{HTTP: httpPort}, secret)
}

// NewInProcessServerWithPorts 和 NewInProcessServer 一样，但可以同时给出 HTTP 以外的端口（比如 RTMP），
// 用来回放走其他协议的用例。
func NewInProcessServerWithPorts(ports Ports, secret string) Server {
	return &inProcessServer{ports: ports, secret: secret}
}

// Target 进程内的服务按 Go 版处理。
func (s *inProcessServer) Target() Target { return TargetGo }

// Ports 只返回创建时给出的端口，没给的端口都不在这个服务上。
func (s *inProcessServer) Ports() Ports { return s.ports }

// Secret 返回创建时给的密钥。
func (s *inProcessServer) Secret() string { return s.secret }

// HTTPBaseURL 返回访问这个服务的 http 根地址。
func (s *inProcessServer) HTTPBaseURL() string {
	return "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(s.ports.HTTP))
}

// WorkDir 进程内的服务没有工作目录。
func (s *inProcessServer) WorkDir() string { return "" }

// ConfigPath 进程内的服务没有配置文件。
func (s *inProcessServer) ConfigPath() string { return "" }

// Logs 进程内的服务没有单独的日志。
func (s *inProcessServer) Logs() string { return "" }

// Alive 进程内的服务随测试进程存活。
func (s *inProcessServer) Alive() error { return nil }

// Close 服务由创建它的测试自己关闭，这里什么都不用做。
func (s *inProcessServer) Close(context.Context) error { return nil }

// CopyFrom 进程内的服务没有远端文件，一律按“不存在”处理。
func (s *inProcessServer) CopyFrom(context.Context, string, string) error { return ErrRemoteNotExist }

// NewCaseWithServer 用调用方已经启动的服务创建用例，只做回放：永远和金样比对，从不录制，
// 也不读 ZLM_TARGET 与 ZLM_RECORD，所以官方版录好的同一份金样既能在黑盒里验 MediaServer，
// 也能在模块测试里验进程内的服务。opt.Name 为空时取测试名。
func NewCaseWithServer(t *testing.T, opt CaseOptions, srv Server) *Case {
	t.Helper()
	name := opt.Name
	if name == "" {
		name = sanitizeCaseName(t.Name())
	}
	if err := checkCaseName(name); err != nil {
		t.Fatal(err)
	}
	pkg := opt.Package
	if pkg == "" {
		pkg = defaultGoldenPackage
	}
	env := caseEnv{
		target:        TargetGo,
		golden:        GoldenPath(t, pkg, name),
		srv:           srv,
		vars:          newVarTable(),
		strictHeaders: opt.StrictHeaders, ignoreStatusReason: opt.IgnoreStatusReason,
		runCLI: unsupportedCLI,
	}
	env.vars.fillFromServer(srv, TargetGo, 0)
	c := newCase(t, env)
	t.Cleanup(c.Finish)
	return c
}
