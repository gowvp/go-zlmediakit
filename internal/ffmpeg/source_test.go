package ffmpeg

import (
	"os"
	"strings"
	"testing"
)

// TestSourceManager_Validation 测试参数校验（本地非推流协议、模板前缀、超时时间）。
func TestSourceManager_Validation(t *testing.T) {
	mgr := NewSourceManager(nil)
	mgr.SetBin(os.Args[0])
	mgr.SetTemplate("%s " + helperFlag + " " + helperSleep + " %s %s")

	// 1. 本地非 RTMP/RTSP/SRT 协议推流拒绝
	_, err := mgr.AddSource("rtsp://127.0.0.1/live", "http://127.0.0.1/out", 1000, false, false, "")
	if err == nil || !strings.Contains(err.Error(), "本服务只支持rtmp/rtsp/srt推流") {
		t.Fatalf("期望协议拒绝错误，实际: %v", err)
	}

	// 2. 超时为 0 或负数报等待超时
	_, err = mgr.AddSource("rtsp://127.0.0.1/live", "rtmp://127.0.0.1/out", 0, false, false, "")
	if err == nil || !strings.Contains(err.Error(), "等待超时") {
		t.Fatalf("期望等待超时，实际: %v", err)
	}
	_, err = mgr.AddSource("rtsp://127.0.0.1/live", "rtmp://127.0.0.1/out", -1, false, false, "")
	if err == nil || !strings.Contains(err.Error(), "等待超时") {
		t.Fatalf("期望等待超时，实际: %v", err)
	}

	// 3. 模板不以 %s 开头报格式错误
	mgr.SetTemplate("bad_template %s %s %s")
	_, err = mgr.AddSource("rtsp://127.0.0.1/live", "rtmp://127.0.0.1/out", 1000, false, false, "")
	if err == nil || !strings.Contains(err.Error(), "ffmpeg cmd template must start with '%s'") {
		t.Fatalf("期望模板前缀错误，实际: %v", err)
	}
}

// TestSourceManager_EmptyList 测试没有任务时返回 nil，确保 API 输出不带 data 字段。
func TestSourceManager_EmptyList(t *testing.T) {
	mgr := NewSourceManager(nil)
	if mgr.ListSource() != nil {
		t.Fatal("空管理器应返回 nil")
	}
	if mgr.DelSource("nonexistent") {
		t.Fatal("删除不存在的任务应返回 false")
	}
}

// TestSourceManager_FieldsAndCleanup 测试任务注册字段与退出清理。
func TestSourceManager_FieldsAndCleanup(t *testing.T) {
	mgr := NewSourceManager(nil)
	key := md5Hex("rtmp://example.com/live/out")

	mgr.mu.Lock()
	mgr.sources[key] = &FFmpegSource{
		Key:     key,
		SrcURL:  "rtsp://example.com/live/in",
		DstURL:  "rtmp://example.com/live/out",
		CmdKey:  "my_cmd",
		FullCmd: "ffmpeg -i in out",
	}
	mgr.mu.Unlock()

	list := mgr.ListSource()
	if len(list) != 1 {
		t.Fatalf("列表长度应为 1，实际: %d", len(list))
	}
	item := list[0]
	for _, field := range []string{"cmd", "dst_url", "ffmpeg_cmd_key", "key", "src_url"} {
		if _, ok := item[field]; !ok {
			t.Fatalf("缺少官方字段 %s: %+v", field, item)
		}
	}
	for _, badField := range []string{"enable_hls", "enable_mp4", "live_sec", "timeout_ms"} {
		if _, ok := item[badField]; ok {
			t.Fatalf("不应包含冗余字段 %s: %+v", badField, item)
		}
	}

	if !mgr.DelSource(key) {
		t.Fatal("删除存在任务应返回 true")
	}
	if mgr.ListSource() != nil {
		t.Fatal("删除后应恢复为 nil")
	}
}

// TestAddSource_ExecutionPaths 测试命令执行失败与远程目的地等待成功分支。
func TestAddSource_ExecutionPaths(t *testing.T) {
	mgr := NewSourceManager(nil)

	// 1. 不存在的可执行程序启动失败
	mgr.SetBin("nonexistent_ffmpeg_bin_12345")
	_, err := mgr.AddSource("rtsp://127.0.0.1/in", "rtmp://127.0.0.1/out", 100, false, false, "")
	if err == nil || err.Error() != "ffmpeg已经退出,exit code = 255" {
		t.Fatalf("不存在程序应报错退出，实际: %v", err)
	}

	// 2. 本地推流等待超时
	mgr.SetBin(os.Args[0])
	mgr.SetTemplate("%s " + helperFlag + " " + helperSleep + " %s %s")
	_, err = mgr.AddSource("rtsp://127.0.0.1/in", "rtmp://127.0.0.1/out", 100, false, false, "")
	if err == nil || err.Error() != "等待超时" {
		t.Fatalf("未注册流应当超时，实际 %v", err)
	}

	// 3. 非本地推流超时存活判定成功
	key, err := mgr.AddSource("rtsp://127.0.0.1/in", "rtmp://remote.server/out", 20, false, false, "")
	if err != nil {
		t.Fatalf("远程存活期望成功，实际报错: %v", err)
	}
	if !mgr.DelSource(key) {
		t.Fatal("清理应当成功")
	}
}
