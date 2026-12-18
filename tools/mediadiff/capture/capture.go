// Package capture 用 ffmpeg 把一路直播流（HTTP-FLV、HTTP-TS、HTTP-fMP4、RTMP、RTSP、HLS）
// 原样拷贝成文件，再交给 mediadiff 比较。
package capture

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	// ffmpegBinary 是要调用的 ffmpeg 可执行文件名，走 PATH 查找。
	ffmpegBinary = "ffmpeg"
	// MaxFrames 是单次抓流最多抓的视频帧数，防止误填超大值把进程挂住。
	MaxFrames = 100000
	// MaxDuration 是单次抓流最长时间。
	MaxDuration = time.Hour
	// maxURLLen 是地址长度上限。
	maxURLLen = 2048
)

// allowedSchemes 是允许的地址协议。
var allowedSchemes = []string{"http", "https", "rtmp", "rtmps", "rtsp", "rtsps"}

// formatByExt 是输出文件后缀到 ffmpeg 容器格式的对应。
var formatByExt = map[string]string{".flv": "flv", ".ts": "mpegts", ".mp4": "mp4", ".mkv": "matroska"}

// Source 描述一次抓流：从哪里抓、抓多久（秒数和帧数二选一）、写到哪里。
type Source struct {
	URL      string
	Duration time.Duration // 按时间停止；和 Frames 二选一
	Frames   int           // 按视频帧数停止；和 Duration 二选一
	Format   string        // 输出容器格式，空表示按输出文件后缀推断
	Output   string
}

// Args 生成 ffmpeg 参数，同时校验输入：地址协议、空白字符、长度，秒数与帧数二选一及上限，输出路径和格式。
func Args(s Source) ([]string, error) {
	if err := checkURL(s.URL); err != nil {
		return nil, err
	}
	stop, err := stopArgs(s)
	if err != nil {
		return nil, err
	}
	format, err := outputFormat(s)
	if err != nil {
		return nil, err
	}
	args := []string{"-hide_banner", "-loglevel", "error", "-y"}
	if strings.HasPrefix(s.URL, "rtsp") {
		args = append(args, "-rtsp_transport", "tcp") // 走 TCP，避免 UDP 丢包让两边结果不稳定
	}
	args = append(args, "-i", s.URL)
	args = append(args, stop...)
	return append(args, "-c", "copy", "-f", format, s.Output), nil
}

// checkURL 校验地址：非空、长度、无空白和控制字符、协议在白名单内（这也挡住了以 - 开头被当成选项的写法）。
func checkURL(raw string) error {
	if raw == "" {
		return errors.New("地址不能为空")
	}
	if len(raw) > maxURLLen {
		return fmt.Errorf("地址超过长度上限 %d", maxURLLen)
	}
	if strings.IndexFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return errors.New("地址里不能有空白或控制字符")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("地址解析失败: %w", err)
	}
	for _, sc := range allowedSchemes {
		if u.Scheme == sc {
			return nil
		}
	}
	return fmt.Errorf("地址协议不支持: %q", u.Scheme)
}

// stopArgs 生成停止条件参数：秒数和帧数必须恰好给一个，并且不超过上限。
func stopArgs(s Source) ([]string, error) {
	byTime, byFrames := s.Duration > 0, s.Frames > 0
	if byTime == byFrames {
		return nil, errors.New("秒数和帧数必须二选一")
	}
	if byTime {
		if s.Duration > MaxDuration {
			return nil, fmt.Errorf("秒数超过上限 %s", MaxDuration)
		}
		return []string{"-t", strconv.FormatFloat(s.Duration.Seconds(), 'f', -1, 64)}, nil
	}
	if s.Frames > MaxFrames {
		return nil, fmt.Errorf("帧数超过上限 %d", MaxFrames)
	}
	return []string{"-frames:v", strconv.Itoa(s.Frames)}, nil
}

// outputFormat 决定输出容器格式：显式指定的必须在支持列表里，否则按输出文件后缀推断。
func outputFormat(s Source) (string, error) {
	if s.Output == "" {
		return "", errors.New("输出文件不能为空")
	}
	if s.Format != "" {
		for _, f := range formatByExt {
			if f == s.Format {
				return f, nil
			}
		}
		return "", fmt.Errorf("格式不支持: %q", s.Format)
	}
	f, ok := formatByExt[strings.ToLower(filepath.Ext(s.Output))]
	if !ok {
		return "", fmt.Errorf("无法从输出文件名 %q 推断格式", s.Output)
	}
	return f, nil
}

// Run 调用 ffmpeg 抓流，失败时错误里带 ffmpeg 的输出方便排查。
func Run(ctx context.Context, s Source) error {
	args, err := Args(s)
	if err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, ffmpegBinary, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("ffmpeg 抓流失败: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
