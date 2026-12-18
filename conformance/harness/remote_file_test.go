package harness

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestMapRemotePath 官方镜像里的绝对路径映射到运行目录：只接受 /opt/media/ 下的路径，跳出去的和别的前缀都拒绝。
func TestMapRemotePath(t *testing.T) {
	root := t.TempDir()
	good := map[string]string{
		"/opt/media/conf/config.ini":     filepath.Join(root, "conf", "config.ini"),
		"/opt/media/conf/../www/a.html":  filepath.Join(root, "www", "a.html"),
		"/opt/media/bin/log/server.log":  filepath.Join(root, "bin", "log", "server.log"),
		"/opt/media/conf/./config.ini":   filepath.Join(root, "conf", "config.ini"),
		"/opt/media/a//b":                filepath.Join(root, "a", "b"),
		"/opt/media/conf/../conf/x.json": filepath.Join(root, "conf", "x.json"),
	}
	for remote, want := range good {
		if got, err := mapRemotePath(root, remote); err != nil || got != want {
			t.Fatalf("%s: %q %v，期望 %q", remote, got, err, want)
		}
	}
	bad := map[string]string{
		"/etc/passwd":                 `不支持的远端路径 "/etc/passwd"：只接受 /opt/media/ 下的绝对路径`,
		"opt/media/conf/config.ini":   `不支持的远端路径 "opt/media/conf/config.ini"：只接受 /opt/media/ 下的绝对路径`,
		"/opt/mediax/conf":            `不支持的远端路径 "/opt/mediax/conf"：只接受 /opt/media/ 下的绝对路径`,
		"/opt/media":                  `不支持的远端路径 "/opt/media"：只接受 /opt/media/ 下的绝对路径`,
		"/opt/media/../etc/passwd":    `远端路径 "/opt/media/../etc/passwd" 超出运行目录`,
		"/opt/media/conf/../../x":     `远端路径 "/opt/media/conf/../../x" 超出运行目录`,
		"/opt/media/..":               `远端路径 "/opt/media/.." 超出运行目录`,
		"/opt/media/conf/../../../..": `远端路径 "/opt/media/conf/../../../.." 超出运行目录`,
	}
	for remote, want := range bad {
		if got, err := mapRemotePath(root, remote); err == nil || err.Error() != want {
			t.Fatalf("%s: %q %v，期望错误 %s", remote, got, err, want)
		}
	}
}

// TestGoServer_CopyFrom Go 版服务取远端文件：存在就拷贝，不存在返回 ErrRemoteNotExist，其他问题是普通错误。
func TestGoServer_CopyFrom(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "conf", "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "conf", "config.ini"), []byte("x=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g := &goServer{root: root}
	local := filepath.Join(t.TempDir(), "copy")
	if err := g.CopyFrom(context.Background(), "/opt/media/conf/config.ini", local); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(local); err != nil || string(data) != "x=1\n" {
		t.Fatalf("拷贝结果 %q %v", data, err)
	}
	err := g.CopyFrom(context.Background(), "/opt/media/conf/none.ini", local)
	if !errors.Is(err, ErrRemoteNotExist) || err.Error() != "远端文件不存在: /opt/media/conf/none.ini" {
		t.Fatalf("不存在的文件: %v", err)
	}
	for _, remote := range []string{"/etc/passwd", "/opt/media/../x"} {
		if err := g.CopyFrom(context.Background(), remote, local); err == nil || errors.Is(err, ErrRemoteNotExist) {
			t.Fatalf("%s 应当是普通错误: %v", remote, err)
		}
	}
}

// TestGoServer_CopyFromDir 取目录时整棵递归复制，子目录里的文件内容一致；空目录也复制成空目录。
func TestGoServer_CopyFromDir(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "bin", "tree", "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "bin", "tree", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "tree", "a", "b", "x.txt"), []byte("deep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "tree", "top.txt"), []byte("top"), 0o644); err != nil {
		t.Fatal(err)
	}
	g := &goServer{root: root}
	local := filepath.Join(t.TempDir(), "copy")
	if err := g.CopyFrom(context.Background(), "/opt/media/bin/tree", local); err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]string{"top.txt": "top", filepath.Join("a", "b", "x.txt"): "deep"} {
		if data, err := os.ReadFile(filepath.Join(local, rel)); err != nil || string(data) != want {
			t.Fatalf("%s: %q %v，期望 %q", rel, data, err, want)
		}
	}
	if info, err := os.Stat(filepath.Join(local, "empty")); err != nil || !info.IsDir() {
		t.Fatalf("空目录没有复制成目录: %v", err)
	}
}

// TestIsDockerCopyNotFound 只有“容器里没有这个文件”才算文件不存在，容器不存在、权限问题都不算。
func TestIsDockerCopyNotFound(t *testing.T) {
	for _, text := range []string{
		"Error response from daemon: Could not find the file /opt/media/x in container abc",
		"Error: No such container:path: abc:/opt/media/x",
		"ERROR RESPONSE: COULD NOT FIND THE FILE /X IN CONTAINER ABC",
	} {
		if !isDockerCopyNotFound(text) {
			t.Fatalf("应当算文件不存在: %q", text)
		}
	}
	for _, text := range []string{
		"Error response from daemon: No such container: abc",
		"Error response from daemon: permission denied",
		"Cannot connect to the Docker daemon",
		"",
	} {
		if isDockerCopyNotFound(text) {
			t.Fatalf("不该算文件不存在: %q", text)
		}
	}
}

// installFakeDocker 在 PATH 最前面放一个假的 docker 脚本：把收到的参数写进文件，向 stderr 输出 stderrText，并以 exit 退出。
func installFakeDocker(t *testing.T, stderrText string, exit string) (argsFile string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("假 docker 用 sh 脚本实现，Windows 上不适用")
	}
	dir := t.TempDir()
	argsFile = filepath.Join(dir, "args.txt")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > '" + argsFile + "'\nprintf '%s\\n' '" + stderrText + "' >&2\nexit " + exit + "\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argsFile
}

// TestDockerCopyFrom 用假 docker 验证参数和错误分类：成功返回 nil；容器里没有文件是 ErrRemoteNotExist；其他失败是普通错误。
func TestDockerCopyFrom(t *testing.T) {
	cases := []struct {
		name, stderr, exit string
		notExist, failed   bool
	}{
		{"成功", "", "0", false, false},
		{"没有这个文件", "Error response from daemon: Could not find the file /opt/media/x in container c1", "1", true, true},
		{"容器不存在", "Error response from daemon: No such container: c1", "1", false, true},
		{"守护进程连不上", "Cannot connect to the Docker daemon", "1", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			argsFile := installFakeDocker(t, tc.stderr, tc.exit)
			err := dockerCopyFrom("c1", "/opt/media/x", "/tmp/dst")
			if (err != nil) != tc.failed || errors.Is(err, ErrRemoteNotExist) != tc.notExist {
				t.Fatalf("err=%v，期望 failed=%t notExist=%t", err, tc.failed, tc.notExist)
			}
			if err != nil && !strings.Contains(err.Error(), tc.stderr) {
				t.Fatalf("报错里应当带上 docker 的原文: %v", err)
			}
			args, readErr := os.ReadFile(argsFile)
			if readErr != nil || string(args) != "cp c1:/opt/media/x /tmp/dst\n" {
				t.Fatalf("docker 参数 %q %v", args, readErr)
			}
		})
	}
}
