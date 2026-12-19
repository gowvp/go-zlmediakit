package webapi

import (
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

// TestRecordDeleteBoundary 只在独立临时目录中放哨兵，确保参数或符号链接都不能指向另一条流。
func TestRecordDeleteBoundary(t *testing.T) {
	e := startAPI(t, "", nil)
	root := t.TempDir()
	dir := filepath.Join(root, "record", "live", "cam")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, extra := range []string{"&period=../other", "&name=../other/keep.mp4", "&period=jump&name=keep.mp4", "&period=.."} {
		t.Run(extra, func(t *testing.T) {
			other := filepath.Join(root, "record", "live", "other")
			if err := os.MkdirAll(other, 0o755); err != nil {
				t.Fatal(err)
			}
			sentinel := filepath.Join(other, "keep.mp4")
			if err := os.WriteFile(sentinel, []byte("保留"), 0o600); err != nil {
				t.Fatal(err)
			}
			if extra == "&period=jump&name=keep.mp4" {
				if err := os.Symlink(other, filepath.Join(dir, "jump")); err != nil {
					t.Skipf("无法建立符号链接 %v", err)
				}
			}
			result := e.apiJSON(t, "/index/api/deleteRecordDirectory?vhost=v&app=live&stream=cam&customized_path="+url.QueryEscape(root)+extra)
			if data, err := os.ReadFile(sentinel); err != nil || string(data) != "保留" || result["code"] != float64(-1) {
				t.Fatalf("应拒绝删除其他流 %v %v", result, err)
			}
		})
	}
}

// TestRecordDeleteCustomTree 验证自定义根目录只删除指定流，回收到根目录就停止，重复删除返回失败。
func TestRecordDeleteCustomTree(t *testing.T) {
	e := startAPI(t, "", nil)
	root := t.TempDir()
	dir := filepath.Join(root, "record", "live", "cam")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "clip.mp4"), []byte("录像"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := "/index/api/deleteRecordDirectory?vhost=v&app=live&stream=cam&customized_path=" + url.QueryEscape(filepath.ToSlash(root))
	for _, code := range []float64{0, -1} {
		result := e.apiJSON(t, target)
		if result["code"] != code || result["path"] != filepath.ToSlash(dir)+"/" {
			t.Fatalf("删除结果 %v，预期 %g", result, code)
		}
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("自定义根目录应保留且为空 %v %v", entries, err)
	}
}

// TestRecordDeleteStreamLink 逐级替换录像目录、应用和流目录，确保同根相对软链也不能改写删除目标。
func TestRecordDeleteStreamLink(t *testing.T) {
	for i, part := range []string{"record", "live", "cam"} {
		t.Run(part, func(t *testing.T) {
			e := startAPI(t, "", nil)
			root := t.TempDir()
			parts := []string{"record", "live", "cam"}
			link := filepath.Join(root, filepath.Join(parts[:i+1]...))
			parts[i] = "other"
			other := filepath.Join(root, filepath.Join(parts...))
			if err := os.MkdirAll(other, 0o700); err != nil {
				t.Fatal(err)
			}
			sentinel := filepath.Join(other, "keep.mp4")
			if err := os.WriteFile(sentinel, []byte("保留"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("other", link); err != nil {
				t.Skipf("无法建立符号链接 %v", err)
			}
			base := filepath.ToSlash(root)
			result := e.apiJSON(t, "/index/api/deleteRecordDirectory?vhost=v&app=live&stream=cam&customized_path="+url.QueryEscape(base)+"&name=keep.mp4")
			if data, err := os.ReadFile(sentinel); err != nil || string(data) != "保留" || result["code"] != float64(-1) || result["path"] != base+"/record/live/cam/keep.mp4" {
				t.Fatalf("必须拒绝同根链接并保留原路径 %v %v", result, err)
			}
		})
	}
}
