package record

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestRecordFastStart 在配置开关两侧各写一次真实录像，直接核对索引和媒体数据的先后。
// 允许超长：每个配置用同一段样片依次核对目录、停止后的关键帧和索引位置，便于定位对应的文件。
func TestRecordFastStart(t *testing.T) {
	src := loadFLVSource(t, filepath.Join(mediaDir, "h264_aac.mp4"))
	for _, flag := range []string{"0", "1"} {
		t.Run(flag, func(t *testing.T) {
			root := t.TempDir()
			cfg := config.New()
			if _, err := cfg.Update(map[string]string{keyFastStart: flag, keyAppName: "clips", keyMP4SavePath: root}, nil, filepath.Join(root, "config.ini")); err != nil {
				t.Fatal(err)
			}
			env := Env{Config: cfg, AbsolutePath: func(rel, base string) string { return filepath.ToSlash(filepath.Join(base, rel)) + "/" }}
			r := env.newRecorder(media.MediaTuple{App: "live", Stream: "cam"}, media.ProtocolOption{})
			for _, tr := range src.tracks {
				r.AddTrack(tr)
			}
			for _, item := range src.frames {
				r.InputFrame(item.frame)
			}
			r.Close()
			for _, item := range src.frames {
				if item.frame.IsKey() {
					r.InputFrame(item.frame)
					break
				}
			}
			if r.cur != nil {
				r.Close()
				t.Fatal("停止后迟到的关键帧重新创建了录像文件")
			}
			paths, err := filepath.Glob(filepath.Join(root, "clips", "live", "cam", "*", "*.mp4"))
			if err != nil || len(paths) != 1 {
				t.Fatalf("录像路径 %v %v", paths, err)
			}
			data, err := os.ReadFile(paths[0])
			if err != nil {
				t.Fatal(err)
			}
			moov, mdat := bytes.Index(data, []byte("moov")), bytes.Index(data, []byte("mdat"))
			if moov < 0 || mdat < 0 || (moov < mdat) != (flag == "1") {
				t.Fatalf("fastStart=%s moov=%d mdat=%d", flag, moov, mdat)
			}
		})
	}
}

// 固定同一秒内的文件名，使两种录像的目标真正重名。
const (
	collisionDate = "2026-12-20/"
	collisionName = "2026-12-20-14-00-08-"
)

type recordNotices chan hook.RecordInfo

// RecordMp4 收集连续录像的实际回调，用来核对序号、大小以及回调次数。
func (n recordNotices) RecordMp4(_ context.Context, info hook.RecordInfo) { n <- info }

// collisionRecorder 固定录制时钟并复用事件源轨道，使不同启动顺序的输入一致。
func collisionRecorder(t *testing.T, m *media.Muxer, env *Env) (*MP4Recorder, recordNotices) {
	t.Helper()
	env.Clock = func() time.Time { return time.Date(2026, 12, 20, 14, 0, 8, 0, time.UTC) }
	n := make(recordNotices, 2)
	env.Hooks = n
	r := env.newRecorder(m.Tuple(), m.Option())
	t.Cleanup(r.Close)
	for _, tr := range m.Tracks(true) {
		r.AddTrack(tr)
	}
	return r, n
}

// recordAudio 输入每帧 20 毫秒的 G711，既能构造不足文件大小下限的短片，也能生成有效成片。
func recordAudio(t *testing.T, r *MP4Recorder, count int) {
	t.Helper()
	for i := range count {
		if !r.InputFrame(media.Frame{Codec: media.CodecG711A, Index: 1, DTS: uint64(100 + i*20), Data: make([]byte, 160)}) {
			t.Fatal("连续录像未写入")
		}
	}
}

// checkNotice 在协程都已停稳后核对回调和实际成片，防止误报事件文件或旧序号。
func checkNotice(t *testing.T, n recordNotices, dir, name string) {
	t.Helper()
	if len(n) != 1 {
		t.Fatalf("连续录像应有一条回调，实际 %d", len(n))
	}
	got := <-n
	path := dir + name
	st, err := os.Stat(path)
	if err != nil || got.FilePath != path || got.FileName != name || got.FileSize != uint64(st.Size()) || got.URL != "record/live/task/"+collisionDate+name {
		t.Fatalf("回调与成片不符 %+v %s %v", got, path, err)
	}
	checkExtraDecode(t, path)
}

// TestRecordEventFirst 同秒先开事件录像，再开连续录像，短片清理和正常发布都不能抢走事件文件。
func TestRecordEventFirst(t *testing.T) {
	for _, count := range []int{1, 16} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m, env := taskSource(t)
				r, n := collisionRecorder(t, m, env)
				path, err := env.StartTask(m, collisionDate+collisionName+"0.mp4", 1000, 30000)
				if err != nil {
					t.Fatal(err)
				}
				for i := range 10 {
					taskAudio(t, m, 1, 120+uint64(i)*20)
				}
				taskReaders(t, m, 1)
				recordAudio(t, r, count)
				r.Close()
				m.Close()
				taskReaders(t, m, 0)
				checkExtraDecode(t, path)
				dir := r.set.folder + collisionDate
				if count == 1 {
					if len(n) != 0 {
						t.Fatal("短片不应触发回调")
					}
				} else {
					checkNotice(t, n, dir, collisionName+"1.mp4")
				}
				if left, err := filepath.Glob(filepath.Join(dir, ".*.mp4")); err != nil || len(left) != 0 {
					t.Fatalf("发现遗留的临时文件 %v %v", left, err)
				}
			})
		})
	}
}

// TestRecordContinuousFirst 连续录像先避开已有成片，事件任务再尝试同名时只能失败，原片和新片都应保留。
func TestRecordContinuousFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, env := taskSource(t)
		r, n := collisionRecorder(t, m, env)
		dir := r.set.folder + collisionDate
		if err := os.MkdirAll(dir, dirMode); err != nil {
			t.Fatal(err)
		}
		old := dir + collisionName + "0.mp4"
		if err := os.WriteFile(old, []byte("previous"), 0600); err != nil {
			t.Fatal(err)
		}
		recordAudio(t, r, 16)
		name := collisionName + "1.mp4"
		if _, err := env.StartTask(m, collisionDate+name, 1000, 0); !errors.Is(err, os.ErrExist) {
			t.Errorf("事件任务应报告文件被占用，实际 %v", err)
		}
		r.Close()
		taskReaders(t, m, 0)
		if got, err := os.ReadFile(old); err != nil || string(got) != "previous" {
			t.Errorf("旧录像被覆盖 %v", err)
		}
		checkNotice(t, n, dir, name)
	})
}

// TestRecordOccupiedNames 同一秒的前十个序号都被占用时，当前帧应返回失败，下一帧仍能继续尝试。
func TestRecordOccupiedNames(t *testing.T) {
	m, env := taskSource(t)
	r, n := collisionRecorder(t, m, env)
	dir := r.set.folder + collisionDate
	if err := os.MkdirAll(dir, dirMode); err != nil {
		t.Fatal(err)
	}
	for i := range 10 {
		if err := os.WriteFile(fmt.Sprintf("%s.%s%d.mp4", dir, collisionName, i), []byte("busy"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if r.InputFrame(media.Frame{Codec: media.CodecG711A, Index: 1, DTS: 80, Data: make([]byte, 160)}) {
		t.Fatal("文件被占满后不应继续写入")
	}
	recordAudio(t, r, 16)
	r.Close()
	select {
	case got := <-n:
		if got.FileName != collisionName+"10.mp4" {
			t.Fatalf("未延续下一个序号 %s", got.FileName)
		}
	case <-time.After(time.Second):
		t.Fatal("没有收到连续录像回调")
	}
	for i := range 10 {
		b, err := os.ReadFile(fmt.Sprintf("%s.%s%d.mp4", dir, collisionName, i))
		if err != nil || string(b) != "busy" {
			t.Fatalf("错误覆盖了序号 %d 的文件 %v", i, err)
		}
	}
}

// TestRecordTargetAppeared 录制过程中目标被其他写入者抢先发布时，原成片必须保留。
func TestRecordTargetAppeared(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, env := taskSource(t)
		r, n := collisionRecorder(t, m, env)
		recordAudio(t, r, 16)
		dir := r.set.folder + collisionDate
		path := dir + collisionName + "0.mp4"
		if err := os.WriteFile(path, []byte("other"), 0600); err != nil {
			t.Fatal(err)
		}
		r.Close()
		synctest.Wait()
		if got, err := os.ReadFile(path); err != nil || string(got) != "other" {
			t.Fatalf("覆盖了其他成片 %v", err)
		}
		checkNotice(t, n, dir, collisionName+"1.mp4")
	})
}
