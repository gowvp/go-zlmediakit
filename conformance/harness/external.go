package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 外部地址模式（attach、dual）用到的环境变量名。
const (
	envAddr         = "ZLM_ADDR"
	envSecret       = "ZLM_SECRET"
	envOracleAddr   = "ZLM_ORACLE_ADDR"
	envOracleSecret = "ZLM_ORACLE_SECRET"
	envGoAddr       = "ZLM_GO_ADDR"
	envGoSecret     = "ZLM_GO_SECRET"
	envAllowMutate  = "ZLM_ALLOW_MUTATE"
)

const (
	// externalRequestTimeout 是向外部服务读取 getServerConfig 的最长时间。
	externalRequestTimeout = 15 * time.Second

	// externalAliveTimeout 是 Alive 探测端口能否连通的最长时间。
	externalAliveTimeout = 3 * time.Second

	// maxExternalConfigBytes 是 getServerConfig 响应体的读取上限；官方版实际只有几十 KB。
	maxExternalConfigBytes = 4 << 20

	// maxPortNumber 是 TCP/UDP 端口号的上限。
	maxPortNumber = 65535

	// hookServerStartedName 是用来反推 Hook 根 URL 的 Hook 名：getServerConfig 回显的是 <根>/on_server_started。
	hookServerStartedName = "on_server_started"
)

// ExternalAddr 是一个已经在运行的 MediaServer：HTTP 的 host:port 和它的 api.secret。
type ExternalAddr struct {
	HostPort string
	Secret   string
}

// parseExternalAddr 校验并整理一组地址和 secret：地址去掉首尾空白，必须是 host:port，
// 主机不能为空也不能带协议或路径，端口 1 到 65535；secret 不能为空。
// 错误里写环境变量名，方便一眼看出是哪个没配对。
func parseExternalAddr(rawAddr, secret, addrEnv, secretEnv string) (ExternalAddr, error) {
	addr := strings.TrimSpace(rawAddr)
	if addr == "" {
		return ExternalAddr{}, fmt.Errorf("%s 没有设置（格式 host:httpPort）", addrEnv)
	}
	if strings.TrimSpace(secret) == "" {
		return ExternalAddr{}, fmt.Errorf("%s 没有设置（对应 %s 服务的 api.secret）", secretEnv, addrEnv)
	}
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return ExternalAddr{}, fmt.Errorf("%s=%q 不是 host:port: %w", addrEnv, addr, err)
	}
	if host == "" || strings.ContainsAny(host, " \t/") {
		return ExternalAddr{}, fmt.Errorf("%s=%q 的主机部分不合法", addrEnv, addr)
	}
	if _, err := parsePort(portText); err != nil {
		return ExternalAddr{}, fmt.Errorf("%s=%q 的端口不合法: %w", addrEnv, addr, err)
	}
	return ExternalAddr{HostPort: addr, Secret: secret}, nil
}

// parsePort 把文本解析成 1 到 65535 的端口号。
func parsePort(text string) (int, error) {
	n, err := strconv.Atoi(text)
	if err != nil {
		return 0, fmt.Errorf("%q 不是数字", text)
	}
	if n < 1 || n > maxPortNumber {
		return 0, fmt.Errorf("%d 超出 1 到 %d", n, maxPortNumber)
	}
	return n, nil
}

// AttachAddrFromEnv 读取 attach 模式的 ZLM_ADDR 与 ZLM_SECRET。
func AttachAddrFromEnv() (ExternalAddr, error) {
	return parseExternalAddr(os.Getenv(envAddr), os.Getenv(envSecret), envAddr, envSecret)
}

// DualAddrsFromEnv 读取 dual 模式里官方版与 Go 版两个服务的地址和 secret。
func DualAddrsFromEnv() (oracle, goSide ExternalAddr, err error) {
	oracle, err = parseExternalAddr(os.Getenv(envOracleAddr), os.Getenv(envOracleSecret), envOracleAddr, envOracleSecret)
	if err != nil {
		return ExternalAddr{}, ExternalAddr{}, err
	}
	goSide, err = parseExternalAddr(os.Getenv(envGoAddr), os.Getenv(envGoSecret), envGoAddr, envGoSecret)
	if err != nil {
		return ExternalAddr{}, ExternalAddr{}, err
	}
	return oracle, goSide, nil
}

// MutateAllowed 表示 ZLM_ALLOW_MUTATE=1：允许会改动外部服务状态的用例运行。
func MutateAllowed() bool {
	return os.Getenv(envAllowMutate) == "1"
}

// externalServer 是测试台不负责启停的外部 MediaServer，实现 Server。端口来自它自己的 getServerConfig。
type externalServer struct {
	target Target
	addr   ExternalAddr
	ports  Ports
	// hookBase 是外部服务自己配置的 Hook 根 URL（取自 hook.on_server_started）；没配置时为空。
	hookBase string
}

// newExternalServer 连接外部服务并读取它的 getServerConfig，填好端口布局；
// 连不上、secret 不对、响应格式不对都返回错误，让用例在开跑前就失败。
func newExternalServer(ctx context.Context, target Target, a ExternalAddr) (*externalServer, error) {
	cfg, err := fetchServerConfig(ctx, a)
	if err != nil {
		return nil, fmt.Errorf("读取外部服务 %s 的 getServerConfig: %w", a.HostPort, err)
	}
	ports, err := portsFromConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("解析外部服务 %s 的 getServerConfig: %w", a.HostPort, err)
	}
	return &externalServer{target: target, addr: a, ports: ports, hookBase: hookBaseFromConfig(cfg)}, nil
}

// HookBase 返回外部服务配置里的 Hook 根 URL；测试台不接管它的 Hook 接收器，用例只能按它自己的配置核对回显。
func (s *externalServer) HookBase() string { return s.hookBase }

// hookBaseFromConfig 从 hook.on_server_started 的值里去掉末尾的 /on_server_started 得到 Hook 根 URL；
// 值为空或不是这种形状时返回空串，让变量表保持默认值。
func hookBaseFromConfig(cfg map[string]any) string {
	text, ok, err := configText(cfg, "hook.on_server_started")
	if err != nil || !ok {
		return ""
	}
	base, found := strings.CutSuffix(text, "/"+hookServerStartedName)
	if !found || base == "" {
		return ""
	}
	return base
}

// fetchServerConfig 请求 getServerConfig 并返回 data[0]；官方版把所有值都写成字符串。
func fetchServerConfig(ctx context.Context, a ExternalAddr) (map[string]any, error) {
	endpoint := "http://" + a.HostPort + "/index/api/getServerConfig?secret=" + url.QueryEscape(a.Secret)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Timeout: externalRequestTimeout}).Do(req)
	if err != nil {
		return nil, err
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxExternalConfigBytes))
	closeErr := resp.Body.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP 状态 %d", resp.StatusCode)
	}
	var out struct {
		Code int              `json:"code"`
		Msg  string           `json:"msg"`
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("响应不是 JSON: %w", err)
	}
	if out.Code != 0 {
		return nil, fmt.Errorf("code=%d msg=%q（检查 secret 是否正确）", out.Code, out.Msg)
	}
	if len(out.Data) == 0 {
		return nil, errors.New("data 为空")
	}
	return out.Data[0], nil
}

// portsFromConfig 按键名从 getServerConfig 取出端口布局：http.port 必须有，其余可以缺（对应功能没开）。
func portsFromConfig(cfg map[string]any) (Ports, error) {
	var p Ports
	var err error
	if p.HTTP, err = configPort(cfg, "http.port", true); err != nil {
		return Ports{}, err
	}
	for key, dst := range map[string]*int{
		"http.sslport": &p.HTTPS, "rtmp.port": &p.RTMP, "rtsp.port": &p.RTSP, "rtp_proxy.port": &p.RTPProxy,
		"rtc.port": &p.RTCUDP, "rtc.tcpPort": &p.RTCTCP, "srt.port": &p.SRT,
	} {
		if *dst, err = configPort(cfg, key, false); err != nil {
			return Ports{}, err
		}
	}
	if p.RTPProxyRangeStart, p.RTPProxyRangeEnd, err = configRange(cfg, "rtp_proxy.port_range"); err != nil {
		return Ports{}, err
	}
	if p.RTCPortRangeStart, p.RTCPortRangeEnd, err = configRange(cfg, "rtc.port_range"); err != nil {
		return Ports{}, err
	}
	return p, nil
}

// configText 取出一个键的字符串值；键不存在返回 ok=false，值不是字符串返回错误。
func configText(cfg map[string]any, key string) (text string, ok bool, err error) {
	v, found := cfg[key]
	if !found {
		return "", false, nil
	}
	s, isString := v.(string)
	if !isString {
		return "", false, fmt.Errorf("%s 的值不是字符串: %v", key, v)
	}
	return s, true, nil
}

// configPort 取出一个端口键；required 为真且缺失时报错，不为真时缺失记为 0。
func configPort(cfg map[string]any, key string, required bool) (int, error) {
	text, ok, err := configText(cfg, key)
	if err != nil {
		return 0, err
	}
	if !ok {
		if required {
			return 0, fmt.Errorf("缺少 %s", key)
		}
		return 0, nil
	}
	n, err := parsePort(text)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return n, nil
}

// configRange 取出形如 "30000-35000" 的端口范围；键不存在记为 0、0，写反或格式不对报错。
func configRange(cfg map[string]any, key string) (start, end int, err error) {
	text, ok, err := configText(cfg, key)
	if err != nil || !ok {
		return 0, 0, err
	}
	from, to, found := strings.Cut(text, "-")
	if !found {
		return 0, 0, fmt.Errorf("%s=%q 应写成 起点-终点", key, text)
	}
	if start, err = parsePort(from); err != nil {
		return 0, 0, fmt.Errorf("%s 的起点: %w", key, err)
	}
	if end, err = parsePort(to); err != nil {
		return 0, 0, fmt.Errorf("%s 的终点: %w", key, err)
	}
	if end < start {
		return 0, 0, fmt.Errorf("%s=%q 的终点小于起点", key, text)
	}
	return start, end, nil
}

// Target 返回创建时指定的目标标识（attach，或 dual 里的 oracle、go 两侧）。
func (e *externalServer) Target() Target { return e.target }

// Ports 返回从 getServerConfig 读到的端口布局。
func (e *externalServer) Ports() Ports { return e.ports }

// Secret 返回外部服务的 api.secret。
func (e *externalServer) Secret() string { return e.addr.Secret }

// HostPort 返回访问 HTTP 用的 host:port；外部服务可能在别的机器上，也可能经过端口映射，所以不用 Ports().HTTP 拼。
func (e *externalServer) HostPort() string { return e.addr.HostPort }

// HTTPBaseURL 返回 HTTP 根地址。
func (e *externalServer) HTTPBaseURL() string { return "http://" + e.addr.HostPort }

// WorkDir 外部服务的工作目录测试台不知道，返回空串。
func (e *externalServer) WorkDir() string { return "" }

// ConfigPath 外部服务的配置文件路径测试台不知道，返回空串。
func (e *externalServer) ConfigPath() string { return "" }

// Logs 说明测试台拿不到外部服务的日志。
func (e *externalServer) Logs() string {
	return fmt.Sprintf("外部服务 %s，测试台没有它的日志", e.addr.HostPort)
}

// Alive 探测 HTTP 端口是否还能连通。
func (e *externalServer) Alive() error {
	conn, err := net.DialTimeout("tcp", e.addr.HostPort, externalAliveTimeout)
	if err != nil {
		return fmt.Errorf("外部服务 %s 连不上: %w", e.addr.HostPort, err)
	}
	_ = conn.Close() // 尽力清理：只探测端口能否连通
	return nil
}

// Close 外部服务不归测试台管，什么也不做。
func (e *externalServer) Close(context.Context) error { return nil }

// CopyFrom 外部服务上取不到文件；返回的错误不是 ErrRemoteNotExist，用例会明确失败而不是记成“文件不存在”。
func (e *externalServer) CopyFrom(context.Context, string, string) error {
	return errors.New("外部地址不支持取文件，需要取文件的用例请设置 CaseOptions.NeedsLocal")
}

// externalSkipReason 返回外部模式（attach、dual）下应当跳过这个用例的原因，不需要跳过返回空串：
// 需要测试台自启服务才能做的事（命令行、Hook 接收器、覆盖配置、取文件）一律跳过；
// 会改动服务状态的用例，没有 ZLM_ALLOW_MUTATE=1 也跳过。
func externalSkipReason(target Target, opt CaseOptions, allowMutate bool) string {
	if !target.External() {
		return ""
	}
	if why := localOnlyReason(opt); why != "" {
		return fmt.Sprintf("外部地址模式（%v）不适用：%s", target, why)
	}
	if m := strings.TrimSpace(opt.Mutates); m != "" && !allowMutate {
		return fmt.Sprintf("用例会改动外部服务（%s），设置 ZLM_ALLOW_MUTATE=1 才执行", m)
	}
	return ""
}

// localOnlyReason 说明用例为什么必须由测试台自己启动服务；不需要则返回空串。
func localOnlyReason(opt CaseOptions) string {
	switch {
	case opt.NoServer:
		return "命令行用例要由测试台自己运行 MediaServer"
	case opt.Start.Hook != nil || len(opt.Start.HookNames) > 0:
		return "需要 Hook 接收器，外部服务的 Hook 地址不归测试台管"
	case len(opt.Start.ExtraOverlays) > 0:
		return "需要覆盖配置，外部服务的配置不归测试台管"
	case opt.Start.Threads > 0:
		return "需要指定 -t 线程数，外部服务的启动参数不归测试台管"
	case opt.NeedsLocal:
		return "用例声明需要自启服务（比如取容器内文件）"
	}
	return ""
}

// gateExternal 在外部模式下按 externalSkipReason 跳过用例；会改状态且被允许时，先把将要做的改动写进日志。
func gateExternal(t *testing.T, target Target, opt CaseOptions) {
	t.Helper()
	if reason := externalSkipReason(target, opt, MutateAllowed()); reason != "" {
		t.Skip(reason)
	}
	if m := strings.TrimSpace(opt.Mutates); target.External() && m != "" {
		t.Logf("将改动外部服务（%v）: %s", target, m)
	}
}

// setupExternal 连接 attach 或 dual 的外部服务，把它们放进 env；连不上直接让用例失败。
func setupExternal(t *testing.T, env *caseEnv) {
	t.Helper()
	ctx, cancel := contextWithTimeout(externalRequestTimeout)
	defer cancel()
	if env.target == TargetAttach {
		setupAttach(ctx, t, env)
		return
	}
	setupDual(ctx, t, env)
}

// setupAttach 连接 ZLM_ADDR 指向的服务，作为用例的唯一被测服务。
func setupAttach(ctx context.Context, t *testing.T, env *caseEnv) {
	t.Helper()
	a, err := AttachAddrFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	srv, err := newExternalServer(ctx, TargetAttach, a)
	if err != nil {
		t.Fatal(err)
	}
	env.srv = srv
	env.vars.fillFromServer(srv, TargetAttach, 0)
}

// setupDual 连接官方版和 Go 版两个服务，各自一张变量表，官方版为主、Go 版为对端。
func setupDual(ctx context.Context, t *testing.T, env *caseEnv) {
	t.Helper()
	oracleAddr, goAddr, err := DualAddrsFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	oracle, err := newExternalServer(ctx, TargetOracle, oracleAddr)
	if err != nil {
		t.Fatalf("官方版一侧: %v", err)
	}
	goSide, err := newExternalServer(ctx, TargetGo, goAddr)
	if err != nil {
		t.Fatalf("Go 版一侧: %v", err)
	}
	d := newDualEnv(oracle, goSide)
	env.srv, env.peer, env.vars, env.peerVars, env.runCLI = d.srv, d.peer, d.vars, d.peerVars, d.runCLI
}

// unsupportedCLI 是外部地址模式的命令行运行函数：外部服务没有可运行的二进制，调用就明确失败。
func unsupportedCLI(context.Context, []string) (CLIResult, error) {
	return CLIResult{}, errors.New("外部地址模式不支持命令行用例")
}
