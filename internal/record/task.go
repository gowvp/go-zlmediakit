package record

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
)

// taskGrace 是直播时间戳不再前进时额外等待的时间，避免一直占用文件和订阅。
const taskGrace = 3 * time.Second

// StartTask 把事件录像写到调用方指定的文件，独立订阅帧环，避免干扰连续录制。
func (e *Env) StartTask(m *media.Muxer, path string, back, forward int) (string, error) {
	snap := e.Config.Snapshot()
	if !strings.HasPrefix(path, "/") {
		path = MP4Dir(snap, e.AbsolutePath, m.Tuple(), m.Option().MP4SavePath) + path
	}
	tracks := m.Tracks(true)
	if len(tracks) == 0 {
		return "", errors.New("frame gop cache disabled, start record event video failed")
	}
	file, err := openTaskFile(path, tracks, snap)
	if err != nil {
		return "", err
	}
	if back < 0 && forward > 0 {
		go file.writeDelayed(m, -time.Duration(back)*time.Millisecond, forward)
		return path, nil
	}
	opts := ring.SubOptions{MaxGop: 1}
	if back > 0 {
		opts.MaxGop = 0
	}
	sub := m.Subscribe(opts)
	if back > 0 {
		if err := file.writeHistory(sub, back, forward); err != nil {
			sub.Close()
			return "", file.finish(err)
		}
	}
	if forward > 0 {
		go file.writeForward(sub, forward, m.IsLive())
		return path, nil
	}
	sub.Close()
	if err := file.finish(nil); err != nil {
		return "", err
	}
	return path, nil
}

// taskFile 独占同目录下的临时文件，只有写完有效录像后才允许替换启动时看到的目标。
type taskFile struct {
	file     *os.File
	mux      *MP4Muxer
	target   string
	previous os.FileInfo
}

// openTaskFile 使用连续录制相同的临时文件名，独占创建，防止两份录像交错写入。
func openTaskFile(path string, tracks []media.Track, snap *config.Snapshot) (*taskFile, error) {
	local := filepath.FromSlash(path)
	dir := filepath.Dir(local)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return nil, err
	}
	previous, err := taskTarget(local)
	if err != nil {
		return nil, err
	}
	mode := os.FileMode(0644)
	if previous != nil {
		mode = previous.Mode().Perm()
	}
	tmp := filepath.Join(dir, tmpPrefix+filepath.Base(local))
	file, err := os.OpenFile(tmp, os.O_CREATE|os.O_RDWR|os.O_EXCL, mode)
	if err != nil {
		return nil, err
	}
	f := &taskFile{file: file, target: local, previous: previous}
	f.mux, err = newRecordMuxer(file, snap)
	if err != nil {
		return nil, f.finish(err)
	}
	for _, tr := range tracks {
		if err := f.mux.AddTrack(tr); err != nil {
			return nil, f.finish(err)
		}
	}
	return f, nil
}

// taskTarget 核实原目标是可写普通文件，防止借改名绕过写权限或跟随符号链接。
func taskTarget(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrInvalid}
	}
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return nil, err
	}
	return info, file.Close()
}

// writeHistory 只消费订阅瞬间已有的缓存，与后录共用同一个订阅，避免交界处丢帧或重复。
func (f *taskFile) writeHistory(sub *ring.Subscriber[media.FrameRef], back, forward int) error {
	frames := make([]media.Frame, sub.ReplayLen())
	for i := range frames {
		frames[i] = (<-sub.C()).Data.Value()
	}
	for _, frame := range taskWindow(frames, back, forward) {
		if _, err := f.mux.InputFrame(frame); err != nil {
			return err
		}
	}
	return nil
}

// taskWindow 从最后一帧的时间倒推，头部对齐到窗口之前的视频关键帧或配置帧。
// 按官方的反向迭代器边界，裁尾时再保留匹配视频帧后的一个样本。两次扫描合计 O(n)。
func taskWindow(frames []media.Frame, back, forward int) []media.Frame {
	if len(frames) == 0 {
		return nil
	}
	now := frames[len(frames)-1].DTS
	for i := len(frames) - 1; i >= 0; i-- {
		f := frames[i]
		if f.Codec.TrackType() == media.TrackVideo && (f.IsKey() || f.IsConfig()) && now > f.DTS && now-f.DTS > uint64(back) {
			frames = frames[i:]
			break
		}
	}
	if forward < 0 && now > uint64(-forward) {
		end := now - uint64(-forward)
		for i := len(frames) - 1; i >= 0; i-- {
			if frames[i].Codec.TrackType() == media.TrackVideo && frames[i].DTS < end {
				return frames[:min(i+2, len(frames))]
			}
		}
	}
	return frames
}

// writeDelayed 到点时才订阅最新的一个 GOP，等待期间源关闭就立即回收文件。
func (f *taskFile) writeDelayed(m *media.Muxer, delay time.Duration, forward int) {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-m.Done():
		f.finishAsync(nil)
	case <-timer.C:
		f.writeForward(m.Subscribe(ring.SubOptions{MaxGop: 1}), forward, m.IsLive())
	}
}

// writeForward 按首个有效时间戳所在轨道截止，只有直播要在时间戳停滞时兜底。
func (f *taskFile) writeForward(sub *ring.Subscriber[media.FrameRef], forward int, live bool) {
	defer sub.Close()
	var result error
	defer func() { f.finishAsync(result) }()
	var deadline <-chan time.Time
	if live {
		timer := time.NewTimer(time.Duration(forward)*time.Millisecond + taskGrace)
		defer timer.Stop()
		deadline = timer.C
	}
	var start uint64
	var selected int
	for {
		select {
		case <-deadline:
			return
		case it, ok := <-sub.C():
			if !ok {
				if err := sub.Err(); err != nil && !errors.Is(err, ring.ErrRingClosed) {
					result = err
				}
				return
			}
			frame := it.Data.Value()
			index := taskTrack(frame)
			if start == 0 {
				start, selected = frame.DTS, index
			}
			if index == selected && frame.DTS > start && frame.DTS-start > uint64(forward) {
				return
			}
			if _, err := f.mux.InputFrame(frame); err != nil {
				result = err
				return
			}
		}
	}
}

// taskTrack 优先使用源提供的轨道号，默认零值按媒体类型区分音视频，与帧探测的编号一致。
func taskTrack(frame media.Frame) int {
	if frame.Index != 0 {
		return frame.Index
	}
	return int(frame.Codec.TrackType())
}

// finishAsync 统一记录异步任务的收尾错误，调用方已经收到接口响应。
func (f *taskFile) finishAsync(err error) {
	if err := f.finish(err); err != nil {
		slog.Warn("任务录像收尾失败", "file", f.file.Name(), "err", err)
	}
}

// finish 只发布写完的有效样本。删除或发布前先核对临时文件身份，防止误操作其他任务的文件。
func (f *taskFile) finish(result error) error {
	publish := result == nil && f.mux.started
	if publish {
		result = f.mux.Close()
	}
	tmp := f.file.Name()
	own, err := f.file.Stat()
	result = errors.Join(result, err, f.file.Close())
	current, err := os.Lstat(tmp)
	if err != nil {
		return errors.Join(result, err)
	}
	if own == nil || !os.SameFile(own, current) {
		return errors.Join(result, &os.PathError{Op: "close", Path: tmp, Err: os.ErrExist})
	}
	if result == nil && publish {
		if result = f.publish(); result == nil {
			return nil
		}
	}
	return errors.Join(result, os.Remove(tmp))
}

// publish 再次核对原录像的身份和内容变动，录制中新增或被替换的文件不能覆盖。
func (f *taskFile) publish() error {
	now, err := taskTarget(f.target)
	if err != nil {
		return err
	}
	old := f.previous
	if (old == nil) != (now == nil) || old != nil && (!os.SameFile(old, now) || old.Mode() != now.Mode() || old.Size() != now.Size() || !old.ModTime().Equal(now.ModTime())) {
		return &os.PathError{Op: "rename", Path: f.target, Err: os.ErrExist}
	}
	return os.Rename(f.file.Name(), f.target)
}
