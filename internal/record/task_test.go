package record

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

type taskVOD struct{ media.Origin }

// Type 标明是点播，让测试能独立控制播放进度和墙钟，不依赖网络调度。
func (taskVOD) Type() media.OriginType { return media.OriginMP4VOD }

// taskSource 为每条测试音轨登记独立索引，默认只建一条，避免把其他轨道的帧误当成已登记的输入。
func taskSource(t *testing.T, indexes ...int) (*media.Muxer, *Env) {
	t.Helper()
	if len(indexes) == 0 {
		indexes = []int{1}
	}
	cfg := media.MuxerConfig{GopCache: 4, NoneReaderDelay: time.Hour, Sink: media.SinkConfig{WaitTrackReady: time.Second}}
	m := media.NewMuxer(media.MediaTuple{App: "live", Stream: "task"}, media.ProtocolOption{EnableAudio: true, MaxTrack: uint64(len(indexes))}, nil, cfg, media.MuxerEvents{})
	t.Cleanup(m.Close)
	for _, index := range indexes {
		tr, err := media.NewG711Track(media.CodecG711A, nil)
		if err != nil {
			t.Fatal(err)
		}
		tr.SetIndex(index)
		if !m.Sink().AddTrack(tr) {
			t.Fatalf("无法添加音轨 %d", index)
		}
	}
	for _, index := range indexes {
		taskAudio(t, m, index, 100)
	}
	dir := filepath.ToSlash(t.TempDir()) + "/"
	return m, &Env{Config: config.New(), AbsolutePath: func(string, string) string { return dir }}
}

// taskAudio 送入固定大小的样本，用可控的媒体时间检验停帧恢复和跨轨道时间差。
func taskAudio(t *testing.T, m *media.Muxer, index int, dts uint64) {
	t.Helper()
	ok, err := m.Sink().InputFrame(media.Frame{Codec: media.CodecG711A, Index: index, DTS: dts, Data: make([]byte, 160)})
	if err != nil || !ok {
		t.Fatalf("送入样本失败 %v", err)
	}
}

// taskReaders 等待事件协程阻塞或退出，再读取订阅数，避免靠真实时间猜测文件是否收尾。
func taskReaders(t *testing.T, m *media.Muxer, want int) {
	t.Helper()
	synctest.Wait()
	if n := m.TotalReaders(); n != want {
		t.Fatalf("剩余订阅 %d，期望 %d", n, want)
	}
}

// TestRecordTaskWindow 暂停点播超过直播兜底时间，再送入另一轨道和等于截止时间的帧，都不能提前收尾。
func TestRecordTaskWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, env := taskSource(t, 1, 2)
		m.SetOrigin(taskVOD{})
		path, err := env.StartTask(m, "vod.mp4", 1000, 200)
		if err != nil {
			t.Fatal(err)
		}
		taskAudio(t, m, 1, 120)
		taskReaders(t, m, 1)
		<-time.After(5 * time.Second)
		taskReaders(t, m, 1)
		taskAudio(t, m, 2, 340)
		taskAudio(t, m, 1, 320)
		taskReaders(t, m, 1)
		taskAudio(t, m, 1, 340)
		taskReaders(t, m, 0)
		b, err := os.ReadFile(path)
		if err != nil || !bytes.Contains(b, []byte("moov")) {
			t.Fatalf("恢复点播后录像未完成 %v", err)
		}
	})
}

// TestRecordTaskClose 检查延时订阅、断流与零窗口。没有任何可录帧时不能留下空文件。
func TestRecordTaskClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, env := taskSource(t)
		empty, err := env.StartTask(m, "empty.mp4", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		delay, err := env.StartTask(m, "delay.mp4", -1500, 200)
		if err != nil {
			t.Fatal(err)
		}
		taskReaders(t, m, 0)
		taskAudio(t, m, 1, 800)
		<-time.After(1500 * time.Millisecond)
		taskReaders(t, m, 1)
		late, err := env.StartTask(m, "late.mp4", -60000, 200)
		if err != nil {
			t.Fatal(err)
		}
		go m.Close()
		taskReaders(t, m, 0)
		for _, path := range []string{empty, late} {
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("无帧任务遗留文件 %s %v", path, err)
			}
		}
		b, err := os.ReadFile(delay)
		if err != nil || !bytes.Contains(b, []byte("moov")) {
			t.Fatalf("提前断流未写入有效索引 %v", err)
		}
	})
}

// TestRecordTaskExisting 让无帧任务指向已有录像，再用短片正常覆盖，分别验证旧内容和尾部边界。
func TestRecordTaskExisting(t *testing.T) {
	m, env := taskSource(t)
	path := filepath.Join(env.AbsolutePath("", ""), "old.mp4")
	old := bytes.Repeat([]byte("existing"), 2048)
	if err := os.WriteFile(path, old, 0600); err != nil {
		t.Fatal(err)
	}
	for _, back := range []int{0, 1000} {
		if _, err := env.StartTask(m, "old.mp4", back, 0); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if back == 0 && !bytes.Equal(b, old) {
			t.Fatal("无帧任务改动了已有录像")
		}
		if back > 0 && (!bytes.Contains(b, []byte("moov")) || bytes.HasSuffix(b, []byte("existing"))) {
			t.Fatal("覆盖录像后内容不完整或含有旧文件的尾部")
		}
	}
}

// TestRecordTaskLiveTimeout 直播不再送帧时仍要结束，避免保留文件和订阅。
func TestRecordTaskLiveTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, env := taskSource(t)
		if _, err := env.StartTask(m, "live.mp4", 1000, 500); err != nil {
			t.Fatal(err)
		}
		taskReaders(t, m, 1)
		<-time.After(4 * time.Second)
		taskReaders(t, m, 0)
	})
}

// TestRecordTaskTrim 直接验证逐帧边界，包含视频之后的一个音频样本和回溯不足的情况。
func TestRecordTaskTrim(t *testing.T) {
	frames := []media.Frame{
		{Codec: media.CodecJPEG, DTS: 100},
		{Codec: media.CodecJPEG, DTS: 200},
		{Codec: media.CodecAAC, DTS: 210},
		{Codec: media.CodecAAC, DTS: 220},
		{Codec: media.CodecJPEG, DTS: 300},
		{Codec: media.CodecAAC, DTS: 400},
	}
	for _, tc := range []struct{ back, forward, start, count int }{
		{100, -100, 1, 2}, {200, 0, 0, 6}, {500, -500, 0, 6}, {50, 0, 4, 2},
	} {
		got := taskWindow(frames, tc.back, tc.forward)
		if len(got) != tc.count || got[0].DTS != frames[tc.start].DTS {
			t.Errorf("窗口 %+v 得到 %v", tc, got)
		}
	}
}

// TestRecordTaskConflict 模拟连续录像暂存中的同名文件，事件录制不能写入、清理或替换它。
func TestRecordTaskConflict(t *testing.T) {
	m, env := taskSource(t)
	dir := env.AbsolutePath("", "")
	tmp := filepath.Join(dir, ".active.mp4")
	if err := os.WriteFile(tmp, []byte("recording"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := env.StartTask(m, "active.mp4", 1000, 0); err == nil {
		t.Fatal("同名连续录像还在写入时事件任务不应启动")
	}
	b, err := os.ReadFile(tmp)
	if err != nil || string(b) != "recording" {
		t.Fatalf("覆盖了连续录像临时文件 %v", err)
	}
}

// TestRecordTaskReplaced 在等待收尾时换掉原目标，随后不得删除或覆盖替换文件。
func TestRecordTaskReplaced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, env := taskSource(t)
		path, err := env.StartTask(m, "same.mp4", 1000, 200)
		if err != nil {
			t.Fatal(err)
		}
		taskReaders(t, m, 1)
		if _, err := env.StartTask(m, "same.mp4", 1000, 0); err == nil {
			t.Fatal("两个并行任务会交错写入同一文件")
		}
		if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
			t.Fatal(err)
		}
		m.Close()
		taskReaders(t, m, 0)
		b, err := os.ReadFile(path)
		if err != nil || string(b) != "replacement" {
			t.Fatalf("错误替换了新文件 %v", err)
		}
	})
}

// TestRecordTaskTempIdentity 不允许通过符号链接替换目标，等候任务也不得回收新换进来的同名临时文件。
func TestRecordTaskTempIdentity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, env := taskSource(t)
		dir := env.AbsolutePath("", "")
		if _, err := env.StartTask(m, "clip.mp4", -2000, 1000); err != nil {
			t.Fatal(err)
		}
		taskReaders(t, m, 0)
		tmp := filepath.Join(dir, ".clip.mp4")
		if err := os.Rename(tmp, tmp+".saved"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tmp, []byte("other"), 0600); err != nil {
			t.Fatal(err)
		}
		m.Close()
		taskReaders(t, m, 0)
		if b, err := os.ReadFile(tmp); err != nil || string(b) != "other" {
			t.Fatalf("误删或修改了其他任务的临时文件 %v", err)
		}
	})
}

// TestRecordTaskSymlink 使用私有目录中的文件检查链接目标不会被覆盖。
func TestRecordTaskSymlink(t *testing.T) {
	m, env := taskSource(t)
	dir := env.AbsolutePath("", "")
	target := filepath.Join(dir, "original.mp4")
	if err := os.WriteFile(target, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "link.mp4")); err != nil {
		t.Skipf("当前环境不支持符号链接 %v", err)
	}
	if _, err := env.StartTask(m, "link.mp4", 1000, 0); err == nil {
		t.Fatal("允许向符号链接写入")
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "original" {
		t.Fatalf("链接目标被覆盖 %v", err)
	}
}
