package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestUpdate 覆盖 Update 的各条规则：未知键、跳过的键、相同值都不算改动，真改动才写文件并通知订阅者。
func TestUpdate(t *testing.T) {
	cfg := New()
	path := filepath.Join(t.TempDir(), "config.ini")
	var reloads int
	cfg.OnReload(func(old, cur *Snapshot) {
		reloads++
		if old.Get("general.flowThreshold") == cur.Get("general.flowThreshold") {
			t.Error("通知里的新旧快照应该不同")
		}
	})
	skip := func(key string) bool { return key == "api.downloadRoot" }

	n, err := cfg.Update(map[string]string{
		"nope.key":              "1",
		"api.downloadRoot":      "/x",
		"general.flowThreshold": cfg.Snapshot().Get("general.flowThreshold"),
	}, skip, path)
	if err != nil || n != 0 || reloads != 0 {
		t.Fatalf("没有真改动: n=%d err=%v reloads=%d", n, err, reloads)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("没有改动不应该写文件")
	}

	n, err = cfg.Update(map[string]string{"general.flowThreshold": "2048", "general.mediaServerId": "abc"}, skip, path)
	if err != nil || n != 2 || reloads != 1 {
		t.Fatalf("两个键改动: n=%d err=%v reloads=%d", n, err, reloads)
	}
	if got := cfg.Snapshot().Get("general.flowThreshold"); got != "2048" {
		t.Fatalf("快照没更新: %q", got)
	}
	b, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(b), "flowThreshold=2048") {
		t.Fatalf("文件内容不对: %v %q", err, b[:min(len(b), 80)])
	}
}

// TestUpdateNilSkipAndWriteError 没有 skip 函数时全部可改；写文件失败时返回错误但改动已经生效。
func TestUpdateNilSkipAndWriteError(t *testing.T) {
	cfg := New()
	bad := filepath.Join(t.TempDir(), "no-such-dir", "config.ini")
	n, err := cfg.Update(map[string]string{"api.downloadRoot": "/y"}, nil, bad)
	if n != 1 || err == nil {
		t.Fatalf("应改动 1 个并报写文件错误: n=%d err=%v", n, err)
	}
	if cfg.Snapshot().Get("api.downloadRoot") != "/y" {
		t.Fatal("写文件失败时改动也应该生效")
	}
}
