//go:build zlmsoak

package conformance

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

const (
	// 与混压复用 20 路代理的规模，每路单独启动五个 RTSP TCP 读者。
	m4ReadersPerProxy = 5
	m4ReaderTotal     = mixedProxyCount * m4ReadersPerProxy
	// 预热不计入这十轮，观察时间跨过默认的 15 秒保活周期。
	m4Windows  = 10
	m4Interval = 2 * time.Second
)

// TestM4ProxyWindow 让最后一名读者单独停滞，确保其余 99 人仍能解码时也不会误报成功。
func TestM4ProxyWindow(t *testing.T) {
	old := make([]mixedCount, 100)
	now := make([]mixedCount, len(old))
	for i := range old {
		old[i] = mixedCount{Video: 10, Audio: 20}
		now[i] = mixedCount{Video: 15, Audio: 30}
	}
	last := len(now) - 1
	if _, err := m4WindowMinimum(old[:last], now[:last]); err == nil {
		t.Fatal("缺一名读者仍然通过")
	}
	for _, bad := range []mixedCount{{10, 30}, {15, 20}, {9, 30}, {15, 19}} {
		now[last] = bad
		if _, err := m4WindowMinimum(old, now); err == nil {
			t.Fatalf("未发现读者停滞或倒退 %v", bad)
		}
	}
	now[last] = mixedCount{Video: 12, Audio: 23}
	if got, err := m4WindowMinimum(old, now); err != nil || got != (mixedCount{Video: 2, Audio: 3}) {
		t.Fatalf("最少新增帧数 %v，错误 %v", got, err)
	}
}

// m4WindowMinimum 逐人比较前后两次计数，返回两种轨道各自的最少新增帧数，每次检查 100 人。
func m4WindowMinimum(old, now []mixedCount) (mixedCount, error) {
	if len(old) != m4ReaderTotal || len(now) != m4ReaderTotal {
		return mixedCount{}, fmt.Errorf("两次读者数分别为 %d、%d，要求均为 %d", len(old), len(now), m4ReaderTotal)
	}
	least := mixedCount{Video: math.MaxInt64, Audio: math.MaxInt64}
	for i, n := range now {
		if !n.advanced(old[i], true) {
			return mixedCount{}, fmt.Errorf("代理 %d 的读者 %d 停滞，帧数 %v → %v", i/m4ReadersPerProxy, i%m4ReadersPerProxy, old[i], n)
		}
		least.Video = min(least.Video, n.Video-old[i].Video)
		least.Audio = min(least.Audio, n.Audio-old[i].Audio)
	}
	return least, nil
}

// TestM4Proxy20x5 用独立官方摄像头驱动 20 个上游会话，避免把编码器和源站开销算到代理上。
func TestM4Proxy20x5(t *testing.T) {
	harness.RequireFFmpeg(t)
	srv := harness.StartServer(t, harness.StartOptions{})
	id, path := harness.MixedProcess(srv)
	t.Logf("被测目标 %v，实例 %s，制品 %s", srv.Target(), id, path)
	t.Setenv("ZLM_TARGET", "oracle")
	camera := harness.StartServer(t, harness.StartOptions{})
	raw, src := proxyCamera(t, camera, "rtsp")
	if srv.Target() == harness.TargetOracle {
		raw = strings.Replace(raw, "127.0.0.1", "host.docker.internal", 1)
	}
	players := m4StartReaders(t, srv, raw)
	shellWaitFor(t, "摄像头有 20 个上游连接", func() bool { return m4Readers(t, camera, "camerartsp") == mixedProxyCount })
	m4Watch(t, srv, players)
	m4Release(t, srv, players)
	shellWaitFor(t, "摄像头连接归零", func() bool { return m4Readers(t, camera, "camerartsp") == 0 })
	if err := src.Stop(); err != nil {
		t.Fatal(err)
	}
	t.Logf("完成回收：代理 %d，读者 %d，摄像头连接为零", mixedProxyCount, len(players))
}

// m4StartReaders 每个读者独立用 FFmpeg 解码 H.264 和 AAC，按代理及读者编号定位停滞的连接。
func m4StartReaders(t *testing.T, srv harness.Server, raw string) []*mixedPlayer {
	t.Helper()
	players := make([]*mixedPlayer, 0, m4ReaderTotal)
	for i := range mixedProxyCount {
		name := mixedProxyID(i)
		res := shellAPI(t, srv, "addStreamProxy", "vhost", pusherVhost, "app", "live", "stream", name, "url", raw, "rtp_type", "0", "enable_hls", "0")
		if res["code"] != float64(0) {
			t.Fatalf("添加代理 %s 失败 %v", name, res)
		}
		addr := "rtsp://" + harness.ServerAddr(srv, srv.Ports().RTSP) + "/live/" + name
		for j := range m4ReadersPerProxy {
			reader := mixedDecode(t, fmt.Sprintf("%s-%d", name, j), nil, "-rtsp_transport", "tcp", "-i", addr)
			players = append(players, reader)
		}
	}
	return players
}

// m4Readers 只接受指定流的单个 RTSP 登记，避免把查询失败或流消失误判成读者清零。
func m4Readers(t *testing.T, srv harness.Server, name string) float64 {
	t.Helper()
	result := shellAPI(t, srv, "getMediaList", "schema", "rtsp", "vhost", pusherVhost, "app", "live", "stream", name)
	rows, ok := result["data"].([]any)
	if result["code"] != float64(0) || !ok || len(rows) != 1 {
		t.Fatalf("RTSP 代理登记异常 %s %v", name, result)
	}
	row, ok := rows[0].(map[string]any)
	if !ok || row["stream"] != name || row["schema"] != "rtsp" {
		t.Fatalf("登记归属不符 %s %v", name, row)
	}
	count, ok := row["readerCount"].(float64)
	if !ok {
		t.Fatalf("缺少读者数 %s", name)
	}
	return count
}

// m4Watch 先等所有读者收到有效帧。每轮检查 20 条代理的人数和 100 名读者两条轨道的进展。
func m4Watch(t *testing.T, srv harness.Server, players []*mixedPlayer) {
	t.Helper()
	old := mixedReady(t, players)
	start := time.Now()
	ticker := time.NewTicker(m4Interval)
	defer ticker.Stop()
	for window := range m4Windows {
		<-ticker.C
		for i := range mixedProxyCount {
			name := mixedProxyID(i)
			if got := m4Readers(t, srv, name); got != m4ReadersPerProxy {
				t.Fatalf("第 %d 轮 %s 有 %v 名读者", window+1, name, got)
			}
		}
		now := mixedRead(t, players)
		least, err := m4WindowMinimum(old, now)
		if err != nil {
			t.Fatalf("第 %d 轮 %v", window+1, err)
		}
		old = now
		elapsed := time.Since(start)
		cpu, rss := m4Sample(t, srv)
		t.Logf("window=%d elapsed=%v readers=%d min_video=%d min_audio=%d cpu=%.2f%% rssKiB=%d", window+1, elapsed, len(now), least.Video, least.Audio, cpu, rss)
	}
}

// m4Sample 用启动句柄锁定目标。Go 进程由 ps 采样，官方取容器 CPU 和 PID 1 的 RSS。
func m4Sample(t *testing.T, srv harness.Server) (float64, int) {
	t.Helper()
	id, path := harness.MixedProcess(srv)
	var raw string
	if srv.Target() == harness.TargetOracle {
		usage := mixedCommand(t, "docker", "stats", "--no-stream", "--format", "{{.CPUPerc}}", id)
		memory := mixedCommand(t, "docker", "exec", id, "awk", "/^VmRSS:/ {print $2}", "/proc/1/status")
		raw = strings.TrimSuffix(strings.TrimSpace(usage), "%") + " " + memory
	} else {
		raw = mixedCommand(t, "ps", "-o", "pcpu=,rss=", "-p", id)
	}
	fields := strings.Fields(raw)
	if len(fields) != 2 {
		t.Fatalf("%s 实例 %s 资源采样不完整 %q", path, id, raw)
	}
	cpu, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || math.IsNaN(cpu) || math.IsInf(cpu, 0) || cpu < 0 {
		t.Fatalf("CPU 读数异常 %q %v", raw, err)
	}
	rss, err := strconv.Atoi(fields[1])
	if err != nil || rss <= 0 {
		t.Fatalf("RSS 读数异常 %q %v", raw, err)
	}
	return cpu, rss
}

// m4Release 停止并等待 100 个播放器退出，再逐一确认 20 个读者计数、代理任务和媒体全部回收。
func m4Release(t *testing.T, srv harness.Server, players []*mixedPlayer) {
	t.Helper()
	for _, p := range players {
		p.cancel()
	}
	for _, p := range players {
		if err := <-p.done; err != nil {
			t.Fatalf("%s 未正常结束 %v", p.name, err)
		}
	}
	for i := range mixedProxyCount {
		name := mixedProxyID(i)
		shellWaitFor(t, "读者退出 "+name, func() bool { return m4Readers(t, srv, name) == 0 })
		key := pusherVhost + "/live/" + name
		del := shellAPI(t, srv, "delStreamProxy", "key", key)
		if del["code"] != float64(0) {
			t.Fatalf("代理删除失败 %s %v", name, del)
		}
		shellWaitFor(t, "代理和媒体注销 "+name, func() bool {
			result := shellAPI(t, srv, "getMediaList", "vhost", pusherVhost, "app", "live", "stream", name)
			return result["code"] == float64(0) && result["data"] == nil && m4ProxyGone(t, srv, key)
		})
	}
}
