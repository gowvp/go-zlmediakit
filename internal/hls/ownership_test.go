package hls

import (
	"bytes"
	"os"
	"sync"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// mappedRecorder 给相同输出名准备可写轨道，调用方控制实际开始写片的顺序。
func mappedRecorder(t *testing.T, te *testEnv, fmp4 bool) *Recorder {
	t.Helper()
	opt := te.option()
	opt.StreamReplace = "dest"
	r := te.recorder(tupleOf("live", "dest"), opt, fmp4)
	if !r.AddTrack(fakeTrack{codec: media.CodecH264}) {
		t.Fatal("添加视频轨道失败")
	}
	return r
}

// TestMappedHLSOwnership 两个格式各留一个实际写入者，迟来的录制器即使关闭也不能删除原来的文件。
func TestMappedHLSOwnership(t *testing.T) {
	te := newTestEnv(t, nil)
	for _, fmp4 := range []bool{false, true} {
		current := mappedRecorder(t, te, fmp4)
		current.AddTrackCompleted()
		feedVideo(current, 0, 55, 10, 100)
		defer current.Close()
		files := map[string][]byte{}
		for _, name := range []string{current.indexPath(), current.files.segPaths[0]} {
			data, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			files[name] = data
		}
		late := mappedRecorder(t, te, fmp4)
		late.AddTrackCompleted()
		feedVideo(late, 0, 25, 10, 100)
		late.Close()
		te.timers.fireAll()
		for path, want := range files {
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, want) {
				t.Errorf("后来的输出改动了 %s %v", path, err)
			}
		}
	}
	if rows := te.Registry.List("", "", "", "dest"); len(rows) != 2 {
		t.Fatalf("同名不同协议应能共存 %v", rows)
	}
}

// TestMappedHLSCleanup 同秒重开复用索引和切片时，旧的延迟清理必须绕开新文件。
func TestMappedHLSCleanup(t *testing.T) {
	for _, fmp4 := range []bool{false, true} {
		te := newTestEnv(t, nil)
		for round := range 2 {
			r := mappedRecorder(t, te, fmp4)
			r.AddTrackCompleted()
			feedVideo(r, 0, 55, 10, 100)
			if round == 1 {
				te.timers.fireAll()
				if !exists(r.indexPath()) || !exists(r.files.segPaths[0]) {
					t.Errorf("旧定时器误删了 %s", r.indexPath())
				}
			}
			r.Close()
		}
	}
}

// TestMappedHLSRace 八个未登记的推流者同时开始出片，按写入成功的一方判断归属，再并发关闭所有对象。
func TestMappedHLSRace(t *testing.T) {
	for _, fmp4 := range []bool{false, true} {
		te := newTestEnv(t, nil)
		var publishers [8]*Recorder
		var wg sync.WaitGroup
		for i := range publishers {
			publishers[i] = mappedRecorder(t, te, fmp4)
		}
		for _, r := range publishers {
			wg.Go(func() {
				r.AddTrackCompleted()
				feedVideo(r, 0, 55, 10, 100)
			})
		}
		wg.Wait()
		writers := 0
		for _, r := range publishers {
			if r.media.Index() != "" {
				writers++
			}
			wg.Go(r.Close)
		}
		wg.Wait()
		if writers != 1 || len(te.Registry.List("", "", "", "dest")) != 0 {
			t.Fatalf("写入者 %d，或回收不完整", writers)
		}
	}
}

// TestIdleRecorderClose 同名发布都已握手，其中一个没有发送媒体就断开。它不能影响已经在写的另一路，也不能重复关闭等待通道。
func TestIdleRecorderClose(t *testing.T) {
	te := newTestEnv(t, nil)
	idle := te.newRecorder(tupleOf("live", "dest"), te.option())
	current := mappedRecorder(t, te, false)
	defer current.Close()
	current.AddTrackCompleted()
	feedVideo(current, 0, 55, 10, 100)
	idle.Close()
	idle.Close()
	te.timers.fireAll()
	if !exists(current.indexPath()) || te.Registry.Find(media.SchemaHLS, media.DefaultVhost, "live", "dest") != current.media.Source() {
		t.Fatal("空闲对象关闭影响到在播流")
	}
}
