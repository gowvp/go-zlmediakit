//go:build unix

package snap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// nameTooLong 是「文件名太长」用例里单段名的长度：Linux 和 macOS 的单段名上限都是 255 字节，300 一定超出。
const nameTooLong = 300

// TestDeleteDirectory_symlinkNotFollowed 截图目录里的符号链接只删链接本身，不钻进去删目标里的内容
// （官方版会钻进去，这是登记在 docs/deviations.md 里的差异）。
func TestDeleteDirectory_symlinkNotFollowed(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "./logo.png", "")
	outside := filepath.Join(e.dir, "outside")
	mkfile(t, filepath.Join(outside, "keep.txt"), "keep")
	stream := filepath.Join(e.dir, "snap", "v", "a", "s")
	if err := os.MkdirAll(stream, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(stream, "link")); err != nil {
		t.Fatal(err)
	}
	e.svc.DeleteDirectory("v", "a", "s", "")
	if exists(filepath.Join(stream, "link")) {
		t.Fatal("链接应被删掉")
	}
	if !exists(filepath.Join(outside, "keep.txt")) {
		t.Fatal("链接指向的目录里的内容不应被删")
	}
}

// TestDeleteDirectory_nameTooLong 单段名超过 255 字节（系统报「文件名太长」）时什么都不删，已有的截图原样保留，
// 函数照常返回（接口层照样回成功）。
func TestDeleteDirectory_nameTooLong(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "./logo.png", "")
	keep := filepath.Join(e.dir, "snap", "v", "a", "s", "1.jpeg")
	mkfile(t, keep, "x")
	e.svc.DeleteDirectory(strings.Repeat("a", nameTooLong), "a", "s", "")
	e.svc.DeleteDirectory("v", "a", "s", strings.Repeat("b", nameTooLong))
	if !exists(keep) {
		t.Fatal("名字过长的删除请求不应影响已有截图")
	}
}

// TestDeleteDirectory_notDirectory 路径中间一段是普通文件（系统报「不是目录」）时什么都不删，
// 也不会向上清理；官方版 remove 失败后直接返回失败。
func TestDeleteDirectory_notDirectory(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "./logo.png", "")
	file := filepath.Join(e.dir, "snap", "v", "a", "1.jpeg")
	mkfile(t, file, "x")
	e.svc.DeleteDirectory("v", "a", "1.jpeg", "s")
	e.svc.DeleteDirectory("v", "a", "1.jpeg", "s/")
	if !exists(file) {
		t.Fatal("普通文件不应被当成目录删掉")
	}
}

// TestDeleteDirectory_fileWithSlash 最后一段是普通文件而路径以斜杠结尾（file 为空）时，官方版先去掉末尾的斜杠再删，
// 文件照样被删掉，随后变空的上级目录一路向上清理。
func TestDeleteDirectory_fileWithSlash(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "./logo.png", "")
	root := filepath.Join(e.dir, "snap")
	mkfile(t, filepath.Join(root, "v", "a", "1.jpeg"), "x")
	e.svc.DeleteDirectory("v", "a", "1.jpeg", "")
	if exists(root) {
		t.Fatal("文件删掉后，变空的上级目录（含截图根目录）应一路清理")
	}
}
