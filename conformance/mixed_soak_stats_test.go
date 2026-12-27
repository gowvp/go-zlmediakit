//go:build zlmsoak

package conformance

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// mixedResources 在进程启动、稳态和注销后分别取样。容器内的 MediaServer 是 PID 1，官方版没有 goroutine。
func mixedResources(t *testing.T, srv harness.Server, phase string) {
	id, path := harness.MixedProcess(srv)
	var rss, fd, g int
	if phase == "idle" {
		t.Log("进程", id, path)
	}
	if srv.Target() == harness.TargetOracle {
		out := mixedCommand(t, "docker", "exec", id, "sh", "-c", `awk '/^VmRSS:/ {print $2}' /proc/1/status; ls /proc/1/fd | wc -l`)
		if n, err := fmt.Sscan(out, &rss, &fd); err != nil || n != 2 {
			t.Fatalf("容器资源 %q %v", out, err)
		}
	} else {
		if phase == "idle" {
			mixedBuild(t, path)
		}
		if n, err := fmt.Sscan(mixedCommand(t, "ps", "-o", "rss=", "-p", id), &rss); err != nil || n != 1 {
			t.Fatal(err)
		}
		if runtime.GOOS == "linux" {
			files, err := os.ReadDir("/proc/" + id + "/fd")
			if err != nil {
				t.Fatal(err)
			}
			fd = len(files)
		} else {
			fd = strings.Count(mixedCommand(t, "lsof", "-nP", "-a", "-p", id, "-d", "0-999999", "-Ff"), "\nf")
		}
		g = mixedGoroutines(t, srv)
	}
	if rss < 1 || fd < 1 {
		t.Fatal("资源采样无效", rss, fd)
	}
	t.Logf("sample phase=%s rssKiB=%d fd=%d goroutines=%d", phase, rss, fd, g)
}

// mixedBuild 核对真正被执行的文件和编译开关，拒绝把外层测试的竞态标志当作服务端证据。
func mixedBuild(t *testing.T, path string) {
	info := mixedCommand(t, "go", "version", "-m", path)
	race := strings.Contains(info, "-race=true")
	if race != (os.Getenv("ZLM_MIXED") == "race") || !strings.Contains(info, "zlmsoak") {
		t.Fatal("服务构建参数不符", info)
	}
	t.Logf("服务 race=%v", race)
}

// mixedCommand 给资源探测单独设置超时，采样失败要带出实际错误。
func mixedCommand(t *testing.T, name string, args ...string) string {
	ctx, cancel := context.WithTimeout(t.Context(), mixedTick)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v %s", name, err, out)
	}
	return string(out)
}

// mixedGoroutines 只接受当前进程刚写出的采样，避免日志截断或旧数据伪造平稳曲线。
func mixedGoroutines(t *testing.T, srv harness.Server) int {
	var g int
	shellWaitFor(t, "进程内协程采样", func() bool {
		log := srv.Logs()
		i := strings.LastIndex(log, "zlmsoak ")
		if i < 0 {
			return false
		}
		var at int64
		n, err := fmt.Sscanf(log[i:], "zlmsoak %d %d", &at, &g)
		return n == 2 && err == nil && g > 0 && time.Now().Unix()-at <= 2
	})
	return g
}

// mixedRead 收集每个播放器的实际解码进度，提前退出和错误都直接报告。
func mixedRead(t *testing.T, players []*mixedPlayer) []mixedCount {
	samples := make([]mixedCount, len(players))
	for i, p := range players {
		select {
		case err := <-p.done:
			t.Fatalf("播放器 %s 停止 %v", p.name, err)
		default:
			samples[i] = p.frames()
		}
	}
	return samples
}

// mixedReady 给建流和解码留独立的预热时间，所有播放器都收到帧才返回。
func mixedReady(t *testing.T, players []*mixedPlayer) []mixedCount {
	deadline := time.Now().Add(mixedWarmup)
	for {
		values := mixedRead(t, players)
		missing := ""
		for i, p := range players {
			if !values[i].advanced(mixedCount{}, p.audio) {
				missing += p.name + " "
			}
		}
		if missing == "" {
			return values
		}
		if time.Now().After(deadline) {
			t.Fatalf("预热未完成 %s %v", missing, values)
		}
		<-time.After(rtpPollInterval)
	}
}

// mixedObserve 逐窗口确认全部轨道仍在推进，将计时、帧数和进程曲线写到同一份日志，耗时和计数不进金样。
func mixedObserve(t *testing.T, srv harness.Server, players []*mixedPlayer, duration time.Duration) {
	if len(players) != mixedProxyCount+mixedPeers+1 {
		t.Fatal("播放路数错误", len(players))
	}
	old := mixedReady(t, players)
	start := time.Now()
	t.Log("初始帧", old)
	for elapsed := mixedTick; elapsed <= duration; elapsed += mixedTick {
		<-time.After(time.Until(start.Add(elapsed)))
		current := mixedRead(t, players)
		t.Logf("elapsed=%v frames=%v", time.Since(start), current)
		for i, p := range players {
			if !current[i].advanced(old[i], p.audio) {
				t.Fatalf("%s 收流停滞 %v → %v", p.name, old[i], current[i])
			}
		}
		old = current
		mixedResources(t, srv, elapsed.String())
		rec := shellAPI(t, srv, "isRecording", "app", "live", "stream", owlLive, "vhost", "__defaultVhost__", "type", "1")
		if rec["status"] != true {
			t.Fatalf("录像中止 %v", rec)
		}
	}
}

// mixedDrain 继续采到业务无人延迟后的首个完整窗口，核对源流和派生流都已消失。
func mixedDrain(t *testing.T, srv harness.Server) {
	const samples = 4 // 一共 40 秒，超过 30 秒的无人观看延迟。
	tick := time.NewTicker(mixedTick)
	defer tick.Stop()
	for i := range samples {
		<-tick.C
		mixedResources(t, srv, fmt.Sprintf("drain%d", i+1))
	}
	all := shellAPI(t, srv, "getMediaList")
	if all["code"] != float64(0) || all["data"] != nil && len(all["data"].([]any)) > 0 {
		t.Fatalf("回收后仍有残留流 %v", all)
	}
}
