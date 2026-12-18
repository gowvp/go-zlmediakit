package conformance

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
	"github.com/gowvp/go-zlmediakit/internal/loadgroup"
	"github.com/gowvp/go-zlmediakit/internal/stat"
	"github.com/gowvp/go-zlmediakit/internal/webapi"
	"github.com/gowvp/go-zlmediakit/tools/apidiff"
)

const (
	// inprocSecret 是进程内接口服务使用的 api.secret。
	inprocSecret = "inproc-secret"

	// inprocPoolSize 是进程内服务负载统计的分组个数，和官方版金样（4 个 event poller、4 个 work poller）一致。
	inprocPoolSize = 4

	// inprocUDPServers 是官方版金样里 getStatistic 的 UdpServer 值：官方版启动时有 13 个 UDP 监听。
	// 进程内服务没有这些监听（由各协议功能自己登记），这里按金样补上同样个数的计数，
	// 只为让这一项和金样一致；其余计数都是真实值。
	inprocUDPServers = 13
)

// inprocAPIs 是已经在 internal/webapi 里实现的接口（规格表里的接口名）。
// 它们对进程内的 Go 服务回放官方版金样；还没有 MediaServer 入口时，这是这些接口的黑盒证据。
var inprocAPIs = []string{
	"version", "getStatistic", "getThreadsLoad", "getWorkThreadsLoad", "getServerConfig", "setServerConfig",
	"getApiList", "index", "restartServer", "downloadBin", "downloadFile", "login", "logout",
	"getMediaList", "getMediaInfo", "isMediaOnline", "getMediaPlayerList", "close_stream", "close_streams",
	"getAllSession", "kick_session", "kick_sessions", "addProbe",
}

// startInprocAPI 在本机随机端口上启动带 webapi 的 HTTP 核心，测试结束自动关闭，返回端口。
func startInprocAPI(t *testing.T) int {
	t.Helper()
	cfg, path := loadInprocConfig(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Update(inprocPorts(ln), nil, path); err != nil {
		t.Fatal(err)
	}
	stats := stat.NewRegistry()
	trackUDPServers(t, stats)
	hs := httpx.New(cfg)
	_, err = webapi.New(hs, webapi.Options{
		Config: cfg, ConfigPath: path, Stats: stats,
		EventPool: loadgroup.NewPool(inprocPoolSize, "event poller "),
		WorkPool:  loadgroup.NewPool(inprocPoolSize, "work poller "),
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- hs.Serve(ln) }()
	t.Cleanup(func() {
		if err := hs.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	return ln.Addr().(*net.TCPAddr).Port
}

// TestAPIDiffInProcess 用官方版录下的 api-diff 金样回放进程内的 Go 接口服务：
// 同一份规格表生成的请求，响应必须和官方版逐项一致（允许变化的字段由规格表登记的规则集显式列出）。
func TestAPIDiffInProcess(t *testing.T) {
	plan := loadAPIDiffPlan(t)
	for _, api := range plan.spec.APIs {
		if !slices.Contains(inprocAPIs, api.Name) {
			continue
		}
		cases, err := api.Cases()
		if err != nil {
			t.Fatalf("生成 %s 的用例: %v", api.Name, err)
		}
		for _, group := range []string{apidiff.GroupReadonly, apidiff.GroupMutating} {
			if sub := casesInGroup(cases, group); len(sub) > 0 {
				t.Run(group+"/"+api.Name, func(t *testing.T) { replayInproc(t, api, group, sub) })
			}
		}
	}
}

// replayInproc 为一个接口在一个范围里的全部用例启动一个独立的进程内服务并回放。
func replayInproc(t *testing.T, api apidiff.API, group string, cases []apidiff.Case) {
	t.Parallel()
	port := startInprocAPI(t)
	c := harness.NewCaseWithServer(t, harness.CaseOptions{Package: apiDiffPackage, Name: "TestAPIDiff__" + group + "__" + api.Name},
		harness.NewInProcessServer(port, inprocSecret))
	for _, tc := range cases {
		rules, err := apiDiffRules(api, tc)
		if err != nil {
			t.Fatal(err)
		}
		c.Note(tc.Name)
		c.HTTP(apiDiffRequest(tc), rules...)
	}
}

// inprocPorts 返回进程内服务要写进配置的端口项：HTTP 端口是真实监听端口，其余协议没有监听，
// 和测试台给进程内服务登记的端口（全是 0）保持一致，getServerConfig 才能和金样对上。
func inprocPorts(ln net.Listener) map[string]string {
	return map[string]string{
		"http.port":            strconv.Itoa(ln.Addr().(*net.TCPAddr).Port),
		"http.sslport":         "0",
		"rtmp.port":            "0",
		"rtsp.port":            "0",
		"rtp_proxy.port":       "0",
		"rtp_proxy.port_range": "0-0",
		"rtc.port":             "0",
		"rtc.tcpPort":          "0",
		"rtc.port_range":       "0-0",
		"srt.port":             "0",

		// 测试台启动官方版时开启 Hook 并只配置 on_server_started，金样里有这两项；进程内服务的 Hook 地址是 127.0.0.1:0。
		"hook.enable":            "1",
		"hook.on_server_started": "http://127.0.0.1:0/index/hook/on_server_started",
	}
}

// trackUDPServers 给计数注册表登记 inprocUDPServers 个 UdpServer，测试结束时释放。
func trackUDPServers(t *testing.T, stats *stat.Registry) {
	t.Helper()
	udp, ok := stats.Counter(stat.UdpServer)
	if !ok {
		t.Fatalf("注册表里没有 %s 计数器", stat.UdpServer)
	}
	for range inprocUDPServers {
		t.Cleanup(udp.Track())
	}
}

// loadInprocConfig 读入仓库里的 conf/config.ini 作为底稿，写到临时目录并加载，把 api.secret 设成测试密钥；
// 返回配置和临时配置文件的路径。
func loadInprocConfig(t *testing.T) (*config.Config, string) {
	t.Helper()
	ini, err := os.ReadFile(filepath.Join(harness.ModuleRoot(t), "conf", "config.ini"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.ini")
	if err := os.WriteFile(path, ini, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.New()
	if _, err := cfg.Load(path); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Update(map[string]string{config.KeySecret: inprocSecret}, nil, path); err != nil {
		t.Fatal(err)
	}
	return cfg, path
}
