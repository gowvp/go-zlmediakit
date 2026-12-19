package snap

import (
	"os"
	"path/filepath"
	"testing"
)

// mkfile 在路径上创建文件（连同目录），内容是 body。
func mkfile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// exists 判断路径是否存在。
func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// TestDeleteDirectory_file 删单个文件：文件没了，所在目录里还有别的文件就保留。
func TestDeleteDirectory_file(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "./logo.png", "")
	root := filepath.Join(e.dir, "snap")
	mkfile(t, filepath.Join(root, "v", "a", "s", "1.jpeg"), "x")
	mkfile(t, filepath.Join(root, "v", "a", "s", "2.jpeg"), "y")
	e.svc.DeleteDirectory("v", "a", "s", "1.jpeg")
	if exists(filepath.Join(root, "v", "a", "s", "1.jpeg")) || !exists(filepath.Join(root, "v", "a", "s", "2.jpeg")) {
		t.Fatal("只应删掉 1.jpeg")
	}
}

// TestDeleteDirectory_cascade 删到最后一个文件、或者删掉整个目录（file 为空，路径以 / 结尾）之后，
// 变空的上级目录一路向上删掉，遇到非空目录才停；连截图根目录本身也会被删（官方版的行为）。
func TestDeleteDirectory_cascade(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "./logo.png", "")
	root := filepath.Join(e.dir, "snap")
	mkfile(t, filepath.Join(root, "v", "a", "s", "1.jpeg"), "x")
	mkfile(t, filepath.Join(root, "v", "b", "t", "1.jpeg"), "y")
	e.svc.DeleteDirectory("v", "a", "s", "")
	if exists(filepath.Join(root, "v", "a")) || !exists(filepath.Join(root, "v", "b", "t", "1.jpeg")) {
		t.Fatal("v/a 变空应被删掉，v/b 不受影响")
	}
	e.svc.DeleteDirectory("v", "b", "t", "1.jpeg")
	if exists(root) {
		t.Fatal("全部删光后截图根目录也应被删掉")
	}
	if !exists(e.dir) {
		t.Fatal("向上清理不应超过截图根目录的上一级，那里还有别的文件")
	}
}

// TestDeleteDirectory_missing 目标不存在什么都不发生，也不会向上清理已有的空目录。
func TestDeleteDirectory_missing(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "./logo.png", "")
	empty := filepath.Join(e.dir, "snap", "v", "a")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	e.svc.DeleteDirectory("v", "a", "nothing", "")
	if !exists(empty) {
		t.Fatal("目标不存在时不应向上清理")
	}
}

// TestDeleteDirectory_dotdot vhost 写成 .. 时路径被限制在截图根目录内（官方版把越界解析成根目录本身），
// 于是整个截图根目录被删光，但根目录之外的文件不受影响。
func TestDeleteDirectory_dotdot(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "./logo.png", "")
	root := filepath.Join(e.dir, "snap")
	mkfile(t, filepath.Join(root, "v", "a", "s", "1.jpeg"), "x")
	e.svc.DeleteDirectory("..", "a", "s", "")
	if exists(root) {
		t.Fatal("截图根目录应被整个删掉")
	}
	if !exists(filepath.Join(e.dir, "logo.png")) {
		t.Fatal("根目录之外的文件不应受影响")
	}
}

// TestParentDir 上一级目录的写法对齐官方：末尾的 / 先去掉，结果以 / 结尾，没有 / 时原样返回。
func TestParentDir(t *testing.T) {
	t.Parallel()
	cases := map[string]string{"/a/b/c": "/a/b/", "/a/b/c/": "/a/b/", "/a": "/", "a": "a", "": ""}
	for in, want := range cases {
		if got := parentDir(in); got != want {
			t.Errorf("parentDir(%q) = %q，期望 %q", in, got, want)
		}
	}
}
