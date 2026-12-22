package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/httpfile"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// 官方版每秒检查一次远端进程或本机流是否仍然在线。
	sourceInterval = time.Second
	// 本机断流重拉至少间隔 20 秒，避免反复拉起同一来源。
	localReplayInterval = 20 * time.Second
	// 远端重新启动失败后，官方版给后续启动留出十秒等待时间。
	retryTimeout = 10 * time.Second
)

// sourceChild 保存一代进程的结果，done 关闭后才读取退出值和日志回收结果。
type sourceChild struct {
	stop   chan struct{}
	done   chan struct{}
	err    error
	notify *runNotify // 启动完成和进程退出的通知，不必等日志收尾
}

// launch 复用截图的启动、日志和回收实现，进程的运行时长由任务生命周期决定。
// 返回时子进程已经启动完成：官方版先同步启动命令再开始计时，这里同样等启动动作做完，
// 机器负载高、拉起进程慢时不会把启动耗时算进等待时限。
func (s *FFmpegSource) launch(m *SourceManager) *sourceChild {
	logBase := m.cfg.Snapshot().Get("ffmpeg.log")
	if logBase != "" {
		logBase = httpfile.AbsolutePath("", logBase, m.exeDir)
	}
	child := &sourceChild{stop: make(chan struct{}), done: make(chan struct{}), notify: newRunNotify()}
	go func() {
		defer close(child.done)
		result, err := runProcess(RunOptions{CmdLine: s.FullCmd, LogBase: logBase, notify: child.notify}, child.stop)
		if err != nil {
			child.err = err
			return
		}
		child.err = fmt.Errorf("ffmpeg已经退出,exit code = %d", result.ExitCode)
	}()
	<-child.notify.started
	return child
}

// exitError 返回进程已退出时的错误：系统错误原样给出，否则是「ffmpeg已经退出,exit code = N」。
// 只能在 notify.exited 关闭之后调用。
func (child *sourceChild) exitError() error {
	if child.notify.err != nil {
		return child.notify.err
	}
	return fmt.Errorf("ffmpeg已经退出,exit code = %d", child.notify.code)
}

// finish 先通知进程退出，再等日志和句柄回收完，下一代才能启动。
func (child *sourceChild) finish() {
	close(child.stop)
	<-child.done
}

// find 只寻找目的地址对应的流，避免同名的其他协议或虚拟主机触发成功。
func (s *FFmpegSource) find(reg *media.Registry) *media.Source {
	if reg == nil {
		return nil
	}
	i := s.info
	return reg.Find(i.Schema, i.Vhost, i.App, i.Stream)
}

// subscribe 只唤醒等待相同目标的任务。缓冲一个通知即可，因为唤醒后还会查询当前注册表。
func (s *FFmpegSource) subscribe(reg *media.Registry) (<-chan struct{}, func()) {
	if !s.local || reg == nil {
		return nil, func() {}
	}
	changed := make(chan struct{}, 1)
	unsubscribe := reg.Changed.Subscribe(func(e media.ChangedEvent) {
		t := e.Source.Tuple()
		if !e.Regist || e.Source.Schema() != s.info.Schema || t.App != s.info.App || t.Stream != s.info.Stream {
			return
		}
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	return changed, unsubscribe
}

// waitReady 本机先订阅再查表以免错过注册。官方版到期才判定进程退出，远端则只检查进程。
func (s *FFmpegSource) waitReady(ctx context.Context, reg *media.Registry, child *sourceChild, timeout time.Duration) (*media.Source, error) {
	// 官方在启动命令并生成日志后才拒绝本机不支持的协议。
	if s.local && s.info.Schema != media.SchemaRTMP && s.info.Schema != media.SchemaRTSP && s.info.Schema != "srt" {
		return nil, errors.New("本服务只支持rtmp/rtsp/srt推流")
	}
	changed, unsubscribe := s.subscribe(reg)
	defer unsubscribe()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		if s.local {
			if src := s.find(reg); src != nil {
				return src, nil
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-changed:
			continue
		case <-timer.C:
			select {
			case <-child.notify.exited:
				return nil, child.exitError()
			default:
			}
			slog.Debug("FFmpeg 到点时进程仍在运行", "key", s.Key, "timeout", timeout, "local", s.local)
			if s.local {
				return nil, errors.New("等待超时")
			}
			return nil, nil
		}
	}
}

// run 只有首次启动失败才清表。运行期异常和定时重启沿用同一任务键，直到用户删除或服务关闭。
func (s *FFmpegSource) run(ctx context.Context, m *SourceManager, ready chan<- error) {
	defer close(s.done)
	last := time.Now()
	timeout := time.Duration(s.TimeoutMs) * time.Millisecond
	for ctx.Err() == nil {
		child := s.launch(m)
		src, err := s.waitReady(ctx, m.reg, child, timeout)
		if err != nil && ready != nil {
			child.finish()
			m.remove(s)
			ready <- err
			return
		}
		if err != nil && ctx.Err() == nil {
			slog.Warn("FFmpeg 重拉失败", "key", s.Key, "err", err)
			if !s.local {
				timeout = retryTimeout
			}
		}
		release := s.bind(m, src)
		if ready != nil {
			ready <- nil
			ready = nil
		}
		s.monitor(ctx, m, child, &last)
		release()
		child.finish()
	}
	if ready != nil {
		ready <- ctx.Err()
	}
}

// monitor 本机依据流是否仍在，远端依据子进程是否退出，周期上限从每次主动重启开始计算。
func (s *FFmpegSource) monitor(ctx context.Context, m *SourceManager, child *sourceChild, last *time.Time) {
	ticker := time.NewTicker(sourceInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			limit := m.cfg.Snapshot().Duration("ffmpeg.restart_sec", time.Second)
			if limit > 0 && now.Sub(*last) > limit {
				*last = now
				return
			}
			if s.local {
				if s.find(m.reg) == nil && now.Sub(*last) > localReplayInterval {
					*last = now
					return
				}
				continue
			}
			select {
			case <-child.done:
				return
			default:
			}
		}
	}
}

// bind 将来源与本次任务绑定，录制开关只向实际转协议器发请求，不自行填写录制状态。
func (s *FFmpegSource) bind(m *SourceManager, src *media.Source) func() {
	if src == nil {
		return func() {}
	}
	release := src.BindFFmpeg(s.SrcURL, func() { m.remove(s) })
	if s.EnableHLS && !src.SetupRecord(media.OutputHLS, true, "", 0) {
		slog.Debug("回推流没有可用的 HLS 录制入口", "key", s.Key)
	}
	if s.EnableMP4 && !src.SetupRecord(media.OutputMP4, true, "", 0) {
		slog.Debug("回推流没有可用的 MP4 录制入口", "key", s.Key)
	}
	return release
}
