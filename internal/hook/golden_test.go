package hook

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/config"
)

// goldenHook 是金样里记录的一次 Hook 请求（只取这里要比对的部分）。
type goldenHook struct {
	Observations []struct {
		Request struct {
			Headers []struct{ Name, Value string }
			Body    string `json:"body_text"`
		}
	}
}

// TestServerStartedMatchesOfficialGolden 用官方版录下的 on_server_started 原始请求（金样）比对 Go 版发出的请求：
// 请求头集合和请求体逐字节一致。金样里的占位符（端口、密钥、Hook 地址）换成测试里实际写进配置的值；
// Content-Length 随体里 Hook 地址的长度变化，只验证等于实际体长。
// 允许超长：在同一测试里保留官方原始请求、唯一批准差异和所有字段的完整比较。
func TestServerStartedMatchesOfficialGolden(t *testing.T) {
	root := harness.ModuleRoot(t)
	raw, err := os.ReadFile(filepath.Join(root, "testdata", "golden", "conformance", "TestHook_serverStarted.json"))
	if err != nil {
		t.Fatal(err)
	}
	var g goldenHook
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	r := newReceiver(t)
	host := strings.TrimPrefix(r.srv.URL, "http://")
	vars := map[string]string{
		"secret": "golden-secret", "mediaServerId": harness.ConformanceMediaServerID,
		"http.port": "18080", "http.sslport": "0", "rtmp.port": "0", "rtsp.port": "0",
		"rtp_proxy.port": "0", "rtp_proxy.port_range": "0-0", "rtc.port": "0", "rtc.tcpPort": "0", "rtc.port_range": "0-0", "srt.port": "0",
		"hook.host": host, "hook.base": r.srv.URL + "/index/hook",
	}
	cfg := loadDefaultConfig(t, root, vars)
	New(cfg, nil).ServerStarted(context.Background())
	r.waitN(t, 1)

	want := g.Observations[0].Request.Body
	for k, v := range vars {
		want = strings.ReplaceAll(want, "{{"+k+"}}", v)
	}
	// 官方金样保留 2048；Go 默认值 512 是 docs/deviations.md 登记的唯一重传缓存差异。
	const officialCache = `"rtc.maxRtpCacheSize" : "2048"`
	if strings.Count(want, officialCache) != 1 {
		t.Fatal("官方重传缓存金样应只出现一次")
	}
	want = strings.Replace(want, officialCache, `"rtc.maxRtpCacheSize" : "512"`, 1)
	if got := r.at(0).raw; got != want {
		t.Errorf("请求体和金样不一致:\n%s", firstDiff(got, want))
	}
	for _, h := range g.Observations[0].Request.Headers {
		switch h.Name {
		case "Content-Length", "Host", "Connection":
		default:
			if got := r.at(0).header.Get(h.Name); got != h.Value {
				t.Errorf("请求头 %s = %q，金样是 %q", h.Name, got, h.Value)
			}
		}
	}
}

// loadDefaultConfig 以仓库里的 conf/config.ini 为底稿创建配置，再按测试台给官方版的方式写入端口、密钥和 Hook 地址。
func loadDefaultConfig(t *testing.T, root string, vars map[string]string) *config.Config {
	t.Helper()
	ini, err := os.ReadFile(filepath.Join(root, "conf", "config.ini"))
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
	updates := map[string]string{
		"api.secret": vars["secret"], config.KeyMediaServerID: vars["mediaServerId"],
		"hook.enable": "1", "hook.on_server_started": vars["hook.base"] + "/on_server_started",
	}
	for _, k := range []string{"http.port", "http.sslport", "rtmp.port", "rtsp.port", "rtp_proxy.port", "rtp_proxy.port_range", "rtc.port", "rtc.tcpPort", "rtc.port_range", "srt.port"} {
		updates[k] = vars[k]
	}
	if _, err := cfg.Update(updates, nil, path); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// firstDiff 返回两段文本第一处不同的行，方便定位。
func firstDiff(got, want string) string {
	g, w := strings.Split(got, "\n"), strings.Split(want, "\n")
	for i := range min(len(g), len(w)) {
		if g[i] != w[i] {
			return "第 " + strconv.Itoa(i+1) + " 行\n  实际: " + g[i] + "\n  金样: " + w[i]
		}
	}
	return "行数不同: 实际 " + strconv.Itoa(len(g)) + "，金样 " + strconv.Itoa(len(w))
}
