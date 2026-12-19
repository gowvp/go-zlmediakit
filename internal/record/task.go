package record

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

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
	file, err := openTaskFile(path, tracks, snap.Bool(keyFastStart))
	if err != nil {
		return "", err
	}
	sub := m.Subscribe(ring.SubOptions{MaxGop: 1})
	if back > 0 {
		if err := file.writeHistory(sub, back); err != nil {
			sub.Close()
			return "", errors.Join(err, file.finish())
		}
	}
	if forward <= 0 {
		sub.Close()
		if err := file.finish(); err != nil {
			return "", err
		}
	} else {
		go file.writeForward(sub, forward)
	}
	return path, nil
}

// openTaskFile 在返回成功之前先建目录和文件，避免异步任务启动失败却回报成功。
func openTaskFile(path string, tracks []media.Track, fast bool) (*openFile, error) {
	local := filepath.FromSlash(path)
	if err := os.MkdirAll(filepath.Dir(local), dirMode); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(local, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	mux, err := NewMP4Muxer(f, fast)
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	for _, tr := range tracks {
		if err := mux.AddTrack(tr); err != nil {
			return nil, errors.Join(err, f.Close())
		}
	}
	return &openFile{file: f, mux: mux}, nil
}

// writeHistory 截取订阅时已入队的历史帧，倒找覆盖回溯窗口的关键帧，后续数据仍走同一订阅。
func (f *openFile) writeHistory(sub *ring.Subscriber[media.Frame], back int) error {
	frames := make([]media.Frame, len(sub.C()))
	for i := range frames {
		frames[i] = (<-sub.C()).Data
	}
	if len(frames) == 0 {
		return nil
	}
	now := frames[len(frames)-1].DTS
	for i := len(frames) - 1; i >= 0; i-- {
		frame := frames[i]
		if (frame.IsKey() || frame.IsConfig()) && frame.DTS+uint64(back) < now {
			frames = frames[i:]
			break
		}
	}
	for _, frame := range frames {
		if _, err := f.mux.InputFrame(frame); err != nil {
			return err
		}
	}
	return nil
}

// writeForward 按第一条轨道的媒体时间截止，断流或直播超时也会收尾，避免留下没有索引的文件。
func (f *openFile) writeForward(sub *ring.Subscriber[media.Frame], forward int) {
	defer sub.Close()
	defer func() {
		if err := f.finish(); err != nil {
			slog.Warn("任务录像收尾失败", "file", f.file.Name(), "err", err)
		}
	}()
	deadline := time.NewTimer(time.Duration(forward)*time.Millisecond + taskGrace)
	defer deadline.Stop()
	var first media.Frame
	started := false
	for {
		select {
		case <-deadline.C:
			return
		case it, ok := <-sub.C():
			if !ok {
				if err := sub.Err(); err != nil && !errors.Is(err, ring.ErrRingClosed) {
					slog.Warn("任务录像订阅中断", "file", f.file.Name(), "err", err)
				}
				return
			}
			frame := it.Data
			if !started {
				first, started = frame, true
			}
			if frame.Codec == first.Codec && frame.DTS > first.DTS+uint64(forward) {
				return
			}
			if _, err := f.mux.InputFrame(frame); err != nil {
				slog.Warn("任务录像写入失败", "file", f.file.Name(), "err", err)
				return
			}
		}
	}
}

// finish 先把索引写完再关闭文件，两步的错误都要交给调用方。
func (f *openFile) finish() error { return errors.Join(f.mux.Close(), f.file.Close()) }
