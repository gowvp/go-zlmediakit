package netx

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/tools/probes/golden"
)

// srtUDPPort 是官方版 srt.port 的默认值；SRT 是永久不做的功能，对照金样时要把它排除，
// 登记见 docs/deviations.md「SRT 端口」。
const srtUDPPort = 9000

// listenGolden 是 testdata/golden/net/listen_ports.json 的结构。
type listenGolden struct {
	TCP    []uint16          `json:"tcp"`
	UDP    []uint16          `json:"udp"`
	Config map[string]string `json:"config"`
	Dual   []struct {
		Proto string `json:"proto"`
		Port  uint16 `json:"port"`
	} `json:"dual_stack"`
}

// loadListenGolden 读取官方版录下的监听端口金样。
func loadListenGolden(t *testing.T) listenGolden {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(golden.Root(), "testdata", "golden", "net", "listen_ports.json"))
	if err != nil {
		t.Fatal(err)
	}
	var g listenGolden
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

// snapshotFrom 用「默认值 + 给定键值」造一份配置快照，走真实的 config.Load 路径。
func snapshotFrom(t *testing.T, kv map[string]string) *config.Snapshot {
	t.Helper()
	sections := map[string][]string{}
	for k, v := range kv {
		sec, name, _ := strings.Cut(k, ".")
		sections[sec] = append(sections[sec], name+"="+v)
	}
	var sb strings.Builder
	for sec, lines := range sections {
		sb.WriteString("[" + sec + "]\n" + strings.Join(lines, "\n") + "\n")
	}
	path := filepath.Join(t.TempDir(), "config.ini")
	if err := os.WriteFile(path, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	c := config.New()
	if _, err := c.Load(path); err != nil {
		t.Fatal(err)
	}
	return c.Snapshot()
}

// ports 把端点按协议分组，端口升序去重，方便和金样比较。
func ports(eps []Endpoint, p Proto) []uint16 {
	var out []uint16
	for _, e := range eps {
		if e.Proto == p {
			out = append(out, e.Port)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// TestLayout_DefaultsMatchOracle 用官方镜像里 config.ini 的端口配置算布局，和官方版实测监听的端口集合逐项对照。
func TestLayout_DefaultsMatchOracle(t *testing.T) {
	g := loadListenGolden(t)
	eps := Layout(snapshotFrom(t, g.Config))
	wantTCP := slices.Clone(g.TCP)
	slices.Sort(wantTCP)
	if got := ports(eps, TCP); !slices.Equal(got, wantTCP) {
		t.Fatalf("TCP 端口 got %v want %v", got, wantTCP)
	}
	// 官方版的 UDP 里含 SRT 的 9000，Go 版不做 SRT，其余必须一致。
	var wantUDP []uint16
	for _, p := range g.UDP {
		if p != srtUDPPort {
			wantUDP = append(wantUDP, p)
		}
	}
	slices.Sort(wantUDP)
	if got := ports(eps, UDP); !slices.Equal(got, wantUDP) {
		t.Fatalf("UDP 端口 got %v want %v", got, wantUDP)
	}
}

// TestLayout_ZeroAndInvalidPorts 端口为 0、空串、非数字、超范围时，按官方版 uint16 转换处理。
func TestLayout_ZeroAndInvalidPorts(t *testing.T) {
	cases := []struct {
		name string
		val  string
		want []uint16 // 期望 http.port 对应的 TCP 端口集合
	}{
		{"zero", "0", nil},
		{"empty", "", nil},
		{"letters", "abc", nil},
		{"negative", "-1", []uint16{65535}},
		{"overflow", "65536", nil},
		{"trailing garbage", "81abc", []uint16{81}},
		{"normal", "8080", []uint16{8080}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			eps := Layout(snapshotFrom(t, map[string]string{
				"http.port": c.val, "http.sslport": "0", "rtsp.port": "0", "rtmp.port": "0",
				"rtp_proxy.port": "0", "rtc.port": "0", "rtc.tcpPort": "0",
				"rtsp.sslport": "0", "rtmp.sslport": "0", "shell.port": "0",
			}))
			if got := ports(eps, TCP); !slices.Equal(got, c.want) {
				t.Fatalf("got %v want %v", got, c.want)
			}
		})
	}
}

// TestLayout_Deterministic 同一份配置算两次，结果完全一致（顺序也一致）。
func TestLayout_Deterministic(t *testing.T) {
	snap := snapshotFrom(t, loadListenGolden(t).Config)
	if a, b := Layout(snap), Layout(snap); !slices.Equal(a, b) {
		t.Fatalf("两次结果不同：%v vs %v", a, b)
	}
}

// TestLayout_FromLoadedConfig 配置里打开可选服务后，布局随之变化，且信令、ICE 用通配地址，其余用 listen_ip。
func TestLayout_FromLoadedConfig(t *testing.T) {
	kv := loadListenGolden(t).Config
	kv["general.listen_ip"] = "127.0.0.1"
	kv["rtsp.sslport"] = "332"
	kv["rtc.signalingPort"] = "3000"
	kv["rtc.icePort"] = "3478"
	eps := Layout(snapshotFrom(t, kv))
	byName := map[string]Endpoint{}
	for _, e := range eps {
		byName[e.Name+"/"+string(e.Proto)] = e
	}
	if e := byName["rtsps/tcp"]; e.Port != 332 || e.Host != "127.0.0.1" {
		t.Fatalf("rtsps: %+v", e)
	}
	if e := byName["signaling/tcp"]; e.Port != 3000 || e.Host != "::" {
		t.Fatalf("signaling: %+v", e)
	}
	if e := byName["ice/udp"]; e.Port != 3478 || e.Host != "::" {
		t.Fatalf("ice: %+v", e)
	}
	if e := byName["rtp_proxy/udp"]; e.Port != 10000 || e.Host != "127.0.0.1" {
		t.Fatalf("rtp_proxy udp: %+v", e)
	}
}

// TestLayout_StartOrder 启动顺序和官方版 main 一致：rtsp、rtmp、http 在前。
func TestLayout_StartOrder(t *testing.T) {
	eps := Layout(snapshotFrom(t, loadListenGolden(t).Config))
	var names []string
	for _, e := range eps {
		names = append(names, e.Name+"/"+string(e.Proto))
	}
	want := []string{"rtsp/tcp", "rtmp/tcp", "http/tcp", "https/tcp", "rtp_proxy/tcp", "rtp_proxy/udp", "rtc/udp", "rtc/tcp"}
	if !slices.Equal(names, want) {
		t.Fatalf("got %v want %v", names, want)
	}
}

// TestLayout_AllDualStackLikeOracle 官方版实测每个监听端口都是 [::] 双栈：
// 金样里的双栈端口集合等于全部端口集合，且 listen_ip 配置就是 "::"；Go 版布局的绑定地址同样是 "::"，
// 双栈由 TestListen_DualStack 验证。
func TestLayout_AllDualStackLikeOracle(t *testing.T) {
	g := loadListenGolden(t)
	if g.Config["general.listen_ip"] != "::" {
		t.Fatalf("listen_ip = %q", g.Config["general.listen_ip"])
	}
	var tcp, udp []uint16
	for _, d := range g.Dual {
		switch Proto(d.Proto) {
		case TCP:
			tcp = append(tcp, d.Port)
		case UDP:
			udp = append(udp, d.Port)
		}
	}
	slices.Sort(tcp)
	slices.Sort(udp)
	wantTCP, wantUDP := slices.Clone(g.TCP), slices.Clone(g.UDP)
	slices.Sort(wantTCP)
	slices.Sort(wantUDP)
	if !slices.Equal(tcp, wantTCP) || !slices.Equal(udp, wantUDP) {
		t.Fatalf("双栈端口 tcp=%v udp=%v，全部端口 tcp=%v udp=%v", tcp, udp, wantTCP, wantUDP)
	}
	for _, e := range Layout(snapshotFrom(t, g.Config)) {
		if e.Host != "::" {
			t.Fatalf("%+v 绑定地址不是 ::", e)
		}
	}
}
