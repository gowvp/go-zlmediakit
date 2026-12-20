package harness

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// TestBlockAt_shellPort 校验 Shell 端口固定在块内 base+5，不和块内其他端口重叠，并出现在 All 列表里。
func TestBlockAt_shellPort(t *testing.T) {
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", t.TempDir())
	p := blockAt(7)
	if want := p.HTTP + 5; p.Shell != want {
		t.Fatalf("Shell=%d，期望 %d", p.Shell, want)
	}
	if !slices.Contains(p.All(), p.Shell) {
		t.Fatalf("All() 里没有 Shell 端口 %d: %v", p.Shell, p.All())
	}
	for name, other := range map[string]int{
		"HTTP": p.HTTP, "HTTPS": p.HTTPS, "RTMP": p.RTMP, "RTSP": p.RTSP, "RTPProxy": p.RTPProxy,
		"RTCUDP": p.RTCUDP, "SRT": p.SRT,
	} {
		if other == p.Shell {
			t.Errorf("Shell 端口和 %s 端口重复：%d", name, other)
		}
	}
}

// shellOverlays 从覆盖项里挑出 [shell] 章节的项，便于断言。
func shellOverlays(overlays []ConfigOverlay) []ConfigOverlay {
	var out []ConfigOverlay
	for _, ov := range overlays {
		if ov.Section == "shell" {
			out = append(out, ov)
		}
	}
	return out
}

// TestBuildOverlays_shell 只有 EnableShell 为真才写 shell.port；默认不写，保证已有用例的 shell.port 仍是 0；
// 额外覆盖项排在 Shell 端口之后，所以用例可以接着改 shell.maxReqSize，也可以覆盖 shell.port。
func TestBuildOverlays_shell(t *testing.T) {
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", t.TempDir())
	p := blockAt(2)

	got, err := buildOverlays("", StartOptions{}, p, TargetGo)
	if err != nil {
		t.Fatal(err)
	}
	if sh := shellOverlays(got); len(sh) != 0 {
		t.Fatalf("默认不应写 shell 覆盖项: %+v", sh)
	}

	opt := StartOptions{
		EnableShell:   true,
		ExtraOverlays: []ConfigOverlay{{Section: "shell", Key: "maxReqSize", Value: "64"}},
	}
	got, err = buildOverlays("", opt, p, TargetGo)
	if err != nil {
		t.Fatal(err)
	}
	want := []ConfigOverlay{
		{Section: "shell", Key: "port", Value: fmt.Sprintf("%d", p.Shell)},
		{Section: "shell", Key: "maxReqSize", Value: "64"},
	}
	if sh := shellOverlays(got); !slices.Equal(sh, want) {
		t.Fatalf("shell 覆盖项 = %+v，期望 %+v", sh, want)
	}
}

// TestBuildOverlays_shellOnRealConfig 把 EnableShell 的覆盖项写进真实底稿：[shell] 章节里 port 恰好出现一次，
// 值是端口块里的 Shell 端口；不开 EnableShell 时底稿里的 port=0 原样保留。
func TestBuildOverlays_shellOnRealConfig(t *testing.T) {
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", t.TempDir())
	base, err := LoadBaseConfig(ModuleRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	p := blockAt(4)
	for _, enable := range []bool{false, true} {
		merged, err := buildMergedConfig(base, StartOptions{EnableShell: enable}, p, TargetGo)
		if err != nil {
			t.Fatal(err)
		}
		_, after, ok := strings.Cut(merged, "[shell]\n")
		if !ok {
			t.Fatalf("合并后的配置里没有 [shell] 章节")
		}
		section, _, _ := strings.Cut(after, "\n[")
		want := "port=0"
		if enable {
			want = fmt.Sprintf("port=%d", p.Shell)
		}
		var portLines []string
		for line := range strings.SplitSeq(section, "\n") {
			if strings.HasPrefix(line, "port=") {
				portLines = append(portLines, line)
			}
		}
		if !slices.Equal(portLines, []string{want}) {
			t.Errorf("EnableShell=%v：[shell] 章节里的 port 行 = %q，期望 [%q]", enable, portLines, want)
		}
	}
}

// TestDockerPortPublishArgs_shell Docker 总是映射 Shell 端口（TCP），这样 shell 用例不需要改容器参数。
func TestDockerPortPublishArgs_shell(t *testing.T) {
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", t.TempDir())
	p := blockAt(1)
	args := dockerPortPublishArgs(p)
	want := fmt.Sprintf("%d:%d", p.Shell, p.Shell)
	if !slices.Contains(args, want) {
		t.Fatalf("docker 参数里没有 %q: %v", want, args)
	}
}

// TestBuildOverlays_rtmps 确认只有显式开启 RTMPS 时才复用闲置端口，避免影响 Shell 及默认配置。
func TestBuildOverlays_rtmps(t *testing.T) {
	p := blockAt(2)
	for _, opt := range []StartOptions{{}, {EnableShell: true}, {EnableRTMPS: true}} {
		got, err := buildOverlays("", opt, p, TargetOracle)
		if err != nil {
			t.Fatal(err)
		}
		want := ConfigOverlay{Section: "rtmp", Key: "sslport", Value: fmt.Sprint(p.Shell)}
		if slices.Contains(got, want) != opt.EnableRTMPS || (len(shellOverlays(got)) > 0) != opt.EnableShell {
			t.Fatalf("端口覆盖项错误：%+v", got)
		}
	}
	if _, err := buildOverlays("", StartOptions{EnableRTMPS: true, EnableShell: true}, p, TargetGo); err == nil {
		t.Fatal("允许同一端口同时用于 RTMPS 和 Shell")
	}
}

// TestBuildOverlays_rtsps 先拒绝重复占用同一端口，再确认只有显式启用时才映射加密入口。
func TestBuildOverlays_rtsps(t *testing.T) {
	p := blockAt(3)
	for _, o := range []StartOptions{{EnableShell: true}, {EnableRTMPS: true}, {EnableSignaling: true}} {
		o.EnableRTSPS = true
		if _, err := buildOverlays("", o, p, TargetOracle); err == nil {
			t.Fatalf("没有拒绝端口冲突 %+v", o)
		}
	}
	want := ConfigOverlay{Section: "rtsp", Key: "sslport", Value: fmt.Sprint(p.Shell)}
	for _, enable := range []bool{false, true} {
		got, err := buildOverlays("", StartOptions{EnableRTSPS: enable}, p, TargetOracle)
		if err != nil || slices.Contains(got, want) != enable {
			t.Fatalf("RTSPS 映射错误 %v %+v", err, got)
		}
	}
}
