package vod

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// TestSequenceClose 让同名加载在打开所有片段后失败，逐段读取验证错误路径确实释放了句柄。
func TestSequenceClose(t *testing.T) {
	_, streams, opt := playbackEnv(t)
	opt.Repeat = true
	opt.Path = fixture + ";" + fixture
	if _, err := Load(t.Context(), streams, opt); err != nil {
		t.Fatal(err)
	}
	m, err := openMovie(opt.Path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = start(t.Context(), streams, opt, m); err == nil {
		t.Fatal("重复加载成功")
	}
	for _, i := range []int{0, len(m.samples) - 1} {
		if _, err = m.samples[i].GetPayload(); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("样本 %d 仍然可读：%v", i, err)
		}
	}
}

// TestSequenceEnd 跳到后一个片段起点，并通过媒体注销检查整个列表在取消后能重新加载。
func TestSequenceEnd(t *testing.T) {
	reg, streams, opt := playbackEnv(t)
	opt.Path = fixture + ";" + fixture
	opt.Repeat = true
	for range 2 {
		ctx, cancel := context.WithCancel(t.Context())
		duration, err := Load(ctx, streams, opt)
		if err != nil || duration != 4000 {
			cancel()
			t.Fatalf("时长 %d，错误 %v", duration, err)
		}
		src := reg.FindAny(opt.Vhost, opt.App, opt.Stream)
		if src == nil || !src.Seek(2000) || src.Seek(4000) || !src.Seek(0) {
			cancel()
			t.Fatal("跨段跳转失败")
		}
		cancel()
		limit := time.NewTimer(2 * time.Second)
		tick := time.NewTicker(time.Millisecond)
		for reg.FindAny(opt.Vhost, opt.App, opt.Stream) != nil {
			select {
			case <-limit.C:
				t.Fatal("取消后仍然在线")
			case <-tick.C:
			}
		}
		tick.Stop()
		limit.Stop()
	}
}

// TestFragmentIndex 对照包含 B 帧和显式基地址的分片文件，校验每帧的大小、标记和时间。
func TestFragmentIndex(t *testing.T) {
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skip(err)
		}
	}
	for _, flags := range []string{"empty_moov+frag_keyframe", "frag_keyframe"} {
		t.Run(flags, func(t *testing.T) { compareFragmentIndex(t, flags) })
	}
}

// compareFragmentIndex 强制每半秒分片，确保电影头里的普通样本和后面的分片都参与逐帧对照。
func compareFragmentIndex(t *testing.T, flags string) {
	path := filepath.Join(t.TempDir(), "fragment.mp4")
	if out, err := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-i", "../../testdata/media/h264_aac.mp4", "-c", "copy", "-movflags", flags, "-frag_duration", "500000", path).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	m, err := openMovie(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = m.file.Close() // 尽力清理：只打开了单个片段
	}()
	b, err := exec.CommandContext(t.Context(), "ffprobe", "-v", "error", "-show_entries", "packet=codec_type,dts_time,pts_time,size,flags", "-of", "json", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct{ Packets []packetInfo }
	if err = json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if len(m.samples) != len(doc.Packets) {
		t.Fatalf("索引 %d，实际 %d", len(m.samples), len(doc.Packets))
	}
	comparePackets(t, m, doc.Packets)
}

// TestSequencePaths 用同名前缀区分完整路径排序和目录遍历顺序，隐藏目录和无关文件不能混入列表。
func TestSequencePaths(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a/1.mp4", "a.mp4", ".hidden/2.mp4", "note.txt"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := moviePaths(root)
	want := []string{filepath.ToSlash(filepath.Join(root, "a.mp4")), filepath.ToSlash(filepath.Join(root, "a/1.mp4"))}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("目录排序 %v，期望 %v，错误 %v", got, want, err)
	}
	list, err := moviePaths(";b.mp4;;a.mp4;b.mp4;")
	if err != nil || !slices.Equal(list, []string{"b.mp4", "a.mp4", "b.mp4"}) {
		t.Fatalf("显式列表 %v，错误 %v", list, err)
	}
	if _, err = openMovie(t.TempDir()); err == nil || err.Error() != emptySequence {
		t.Fatalf("空目录 %v", err)
	}
	if _, err = openMovie(fixture + ";" + filepath.Join(root, "missing.mp4")); err == nil {
		t.Fatal("第二段不存在却成功加载")
	}
}
