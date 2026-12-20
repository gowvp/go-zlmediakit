package record

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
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

// TestRecordFMP4Switch 两路录像并发收帧，配置在首帧之后切换，正在写的文件沿用旧格式，下次开文件才读新值。
func TestRecordFMP4Switch(t *testing.T) {
	src := loadFLVSource(t, filepath.Join(mediaDir, "h264_aac.mp4"))
	root := t.TempDir()
	cfg := config.New()
	env := Env{Config: cfg, AbsolutePath: func(rel, base string) string { return filepath.ToSlash(filepath.Join(base, rel)) + "/" }}
	var recorders []*MP4Recorder
	for _, name := range []string{"left", "right"} {
		recorders = append(recorders, env.newRecorder(media.MediaTuple{App: "live", Stream: name}, media.ProtocolOption{MP4SavePath: root}))
	}
	for _, flag := range []string{"1", "0", "invalid"} {
		if _, err := cfg.Update(map[string]string{"record.enableFmp4": flag}, nil, filepath.Join(root, "config.ini")); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for _, r := range recorders {
			wg.Go(func() {
				r.ResetTracks()
				for _, track := range src.tracks {
					r.AddTrack(track)
				}
				for _, item := range src.frames {
					r.InputFrame(item.frame)
				}
			})
		}
		wg.Wait()
	}
	for _, r := range recorders {
		r.Close()
		r.Close()
		checkRecordSwitch(t, r.set.folder)
	}
}

// checkRecordSwitch 同时检查两种写入器的收尾和临时文件清理，避免重复关闭产生多余的文件。
func checkRecordSwitch(t *testing.T, folder string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(folder, "*", "*"))
	if err != nil || len(files) != 3 {
		t.Fatalf("切换后的录像文件 %v，错误 %v", files, err)
	}
	for i, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		boxes := topLevelTypes(t, data)
		if filepath.Base(path)[0] == '.' || slices.Contains(boxes, "moof") != (i == 0) || slices.Contains(boxes, "mfra") != (i == 0) {
			t.Errorf("文件 %s 结构异常 %v", path, boxes)
		}
	}
}

// TestRecordConfigTail 模拟换片时下一组 SPS、PPS 已经到达而 IDR 交给下一文件的场景，单独的参数集不能算一帧。
func TestRecordConfigTail(t *testing.T) {
	track, key, nonKey := splitVideoFrames(t)
	var out bytes.Buffer
	m := NewFMP4Muxer(&out, false)
	if err := m.AddTrack(track); err != nil {
		t.Fatal(err)
	}
	for _, f := range append(slices.Clone(key), nonKey) {
		if _, err := m.InputFrame(f); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range key {
		if f.IsConfig() {
			f.DTS, f.PTS = nonKey.DTS+1000, nonKey.DTS+1000
			if _, err := m.InputFrame(f); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "segment.mp4")
	if err := os.WriteFile(path, out.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	packets := probeFile(t, path).Packets
	if len(packets) != 2 || !packets[0].Key || packets[1].Key {
		t.Fatalf("应只包含关键帧及下一帧，实际 %+v", packets)
	}
}

// TestRecordFragmentCollision 让零帧和同名的分片任务都碰到旧录像，确认事件任务和连续录像只发布自己写完的文件。
func TestRecordFragmentCollision(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, env := taskSource(t)
		if _, err := env.Config.Update(map[string]string{keyEnableFMP4: "1"}, nil, filepath.Join(t.TempDir(), "config.ini")); err != nil {
			t.Fatal(err)
		}
		r, n := collisionRecorder(t, m, env)
		dir := r.set.folder + collisionDate
		if err := os.MkdirAll(dir, dirMode); err != nil {
			t.Fatal(err)
		}
		old := collisionName + "0.mp4"
		if err := os.WriteFile(dir+old, []byte("previous"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := env.StartTask(m, collisionDate+old, 0, 0); err != nil {
			t.Fatal(err)
		}
		recordAudio(t, r, 16)
		if _, err := env.StartTask(m, collisionDate+collisionName+"1.mp4", 1000, 0); !errors.Is(err, os.ErrExist) {
			t.Fatalf("事件录像没有避开连续录像 %v", err)
		}
		r.Close()
		taskReaders(t, m, 0)
		if b, err := os.ReadFile(dir + old); err != nil || string(b) != "previous" {
			t.Fatalf("旧录像被改写 %v", err)
		}
		checkNotice(t, n, dir, collisionName+"1.mp4")
		b, err := os.ReadFile(dir + collisionName + "1.mp4")
		if err != nil || !slices.Contains(topLevelTypes(t, b), "moof") {
			t.Fatalf("重选文件名后未生成分片录像 %v", err)
		}
	})
}
