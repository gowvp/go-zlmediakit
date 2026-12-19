package webapi

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// repoLogo 读取仓库里的默认占位图，用于和 getSnap 回退结果逐字节比对。
func repoLogo(t *testing.T) []byte {
	t.Helper()
	p := filepath.Join("..", "..", "www", "logo.png")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) != 47255 {
		t.Fatalf("logo.png 长度 %d，期望 47255", len(b))
	}
	return b
}

// TestGetSnap_defaultFallback ffmpeg 不存在时应回默认 logo 图。
func TestGetSnap_defaultFallback(t *testing.T) {
	logo := repoLogo(t)
	dir := t.TempDir()
	logoPath := filepath.Join(dir, "logo.png")
	if err := os.WriteFile(logoPath, logo, 0o644); err != nil {
		t.Fatal(err)
	}
	ini := "[api]\ndefaultSnap=" + filepath.ToSlash(logoPath) + "\nsnapRoot=./snap/\n[ffmpeg]\nbin=/no/such/ffmpeg\nsnap=%s -i %s -y %s\nlog=\n"
	e := startAPI(t, ini, nil)
	target := e.base + "/index/api/getSnap?secret=" + testSecret +
		"&url=rtmp%3A%2F%2F127.0.0.1%3A1%2Fnope&timeout_sec=1&expire_sec=1"
	resp, err := http.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	if !bytes.Equal(body, logo) {
		t.Fatalf("回退图长度 %d，期望 %d", len(body), len(logo))
	}
}

// TestDeleteSnapDirectory_pathTraversal 带 .. 的 vhost 只删 snap 根目录内数据，接口仍返回成功。
func TestDeleteSnapDirectory_pathTraversal(t *testing.T) {
	dir := t.TempDir()
	keep := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(keep, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := startAPI(t, "[api]\nsnapRoot=./snap/\n", func(o *Options) { o.ExeDir = filepath.ToSlash(dir) })
	snapRoot := filepath.Join(dir, "snap")
	if err := os.MkdirAll(filepath.Join(snapRoot, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := e.apiJSON(t, "/index/api/deleteSnapDirectory?vhost=..&app=nested&stream=s")
	if m["code"] != float64(0) {
		t.Fatalf("删除响应: %v", m)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("路径穿越删除了 snap 根之外文件")
	}
}

// TestGetSnap_requiredParams 缺参时返回 -300。
func TestGetSnap_requiredParams(t *testing.T) {
	e := startAPI(t, "", nil)
	m := e.apiJSON(t, "/index/api/getSnap")
	if m["code"] != float64(-300) {
		t.Fatalf("缺参: %v", m)
	}
}
