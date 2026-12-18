package logx

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// 本文件实现滚动日志文件，规则与官方版 FileChannel 一致：
//   - 文件名是「YYYY-MM-DD_NN.log」（本地日期 + 当天的切片序号）；
//   - 启动时扫描目录，当天已有文件就接着最大的序号写；
//   - 日期前进时序号归零，日期回退（时钟被回拨）时序号不归零；
//   - 每隔 60 秒检查一次当前文件大小，超过上限就换新切片；
//   - 每次换文件时清理：先删超过保存天数的，再按个数删最老的（当前文件不删）。

const (
	// sizeCheckInterval 是检查文件大小的最小间隔，避免每条日志都去查文件大小。
	sizeCheckInterval = 60 * time.Second
	// logFileSuffix 是日志文件的扩展名，只有这个扩展名的文件才会被扫描和清理。
	logFileSuffix = ".log"
	// logDateLayout 是文件名里日期部分的格式。
	logDateLayout = "2006-01-02"
	// logDirMode、logFileMode 是创建目录和文件时的权限，交给 umask 裁剪。
	logDirMode  = 0o777
	logFileMode = 0o666
	// secondsPerDay 用来把日期换算成「1970 年以来的第几天」。
	secondsPerDay = 24 * 60 * 60
)

// rollingConfig 是滚动日志的参数。maxSize 单位是字节。
type rollingConfig struct {
	dir      string
	maxDay   int
	maxCount int
	maxSize  int64
	now      func() time.Time
}

// rollingFile 是一个 io.Writer，把日志写进按规则滚动的文件。并发安全。
type rollingFile struct {
	cfg rollingConfig

	mu        sync.Mutex
	files     []string // 已知的日志文件完整路径，按字典序（即时间序）排列
	index     int      // 下一个切片的序号
	lastDay   int64    // 上一条日志所在的天序，未写过时为 -1
	lastCheck time.Time
	file      *os.File
	path      string // 当前文件路径
}

// newRollingFile 创建滚动日志：确保目录存在，扫描已有日志文件并接续当天的序号。
// 文件本身在第一条日志写入时才创建。
func newRollingFile(cfg rollingConfig) (*rollingFile, error) {
	nowFn := cfg.now
	if nowFn == nil {
		nowFn = time.Now
	}
	// 文件名里的日期按本地时区计算，统一转成本地时间，注入的时钟用别的时区也不会错位。
	cfg.now = func() time.Time { return nowFn().Local() }
	if err := os.MkdirAll(cfg.dir, logDirMode); err != nil {
		return nil, fmt.Errorf("创建日志目录失败: %w", err)
	}
	entries, err := os.ReadDir(cfg.dir)
	if err != nil {
		return nil, fmt.Errorf("读取日志目录失败: %w", err)
	}
	rf := &rollingFile{cfg: cfg, lastDay: -1}
	prefix := cfg.now().Format(logDateLayout) + "_"
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, logFileSuffix) {
			continue
		}
		rf.files = append(rf.files, filepath.Join(cfg.dir, name))
		if idx, ok := sliceIndex(name, prefix); ok {
			rf.index = max(rf.index, idx)
		}
	}
	slices.Sort(rf.files)
	return rf, nil
}

// sliceIndex 从形如「2026-12-18_03.log」的文件名里取出序号；名字不以 prefix 开头或格式不对时返回 false。
func sliceIndex(name, prefix string) (int, bool) {
	rest, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return 0, false
	}
	var idx int
	if _, err := fmt.Sscanf(rest, "%d"+logFileSuffix, &idx); err != nil {
		return 0, false
	}
	return idx, true
}

// dayNumber 返回时间 t 所在本地日期是「1970-01-01 以来的第几天」，用来比较日期先后。
func dayNumber(t time.Time) int64 {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / secondsPerDay
}

// Write 写入一条日志：日期变化时换文件，否则按需检查大小，然后写入当前文件。
// 文件打不开时丢弃日志但不报错，避免日志问题拖垮业务。
func (r *rollingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.cfg.now()
	if day := dayNumber(now); day != r.lastDay {
		if r.lastDay != -1 && day > r.lastDay {
			r.index = 0
		}
		r.lastDay = day
		r.changeFile(now)
	} else {
		r.checkSize(now)
	}
	if r.file == nil {
		return len(p), nil
	}
	return r.file.Write(p)
}

// checkSize 每隔 sizeCheckInterval 检查一次当前文件大小，超过上限就换新切片。
func (r *rollingFile) checkSize(now time.Time) {
	if now.Sub(r.lastCheck) <= sizeCheckInterval {
		return
	}
	if r.file != nil {
		if st, err := r.file.Stat(); err == nil && st.Size() > r.cfg.maxSize {
			r.changeFile(now)
		}
	}
	r.lastCheck = now
}

// changeFile 打开（或接续）下一个切片文件，并清理过期文件。
func (r *rollingFile) changeFile(now time.Time) {
	path := filepath.Join(r.cfg.dir, fmt.Sprintf("%s_%02d%s", now.Format(logDateLayout), r.index, logFileSuffix))
	r.index++
	if !slices.Contains(r.files, path) {
		r.files = append(r.files, path)
		slices.Sort(r.files)
	}
	r.openFile(path)
	r.clean(now)
}

// openFile 以追加方式打开日志文件，先关掉旧文件；失败时 file 为 nil，后续日志被丢弃。
func (r *rollingFile) openFile(path string) {
	if r.file != nil {
		_ = r.file.Close() // 尽力清理：旧切片已经写完，关闭失败不影响新文件
		r.file = nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, logFileMode)
	if err != nil {
		fmt.Fprintf(os.Stderr, "无法打开日志文件 %s: %v\n", path, err)
		return
	}
	r.file, r.path = f, path
}

// clean 清理过期日志：先删除保存天数已满的文件（文件名里日期解析不出来的按最老处理），
// 再在文件数超过上限时从最老的开始删，遇到当前正在写的文件就停。
func (r *rollingFile) clean(now time.Time) {
	today := dayNumber(now)
	for len(r.files) > 0 {
		if today < fileDay(r.files[0])+int64(r.cfg.maxDay) {
			break
		}
		r.removeOldest()
	}
	for len(r.files) > r.cfg.maxCount && r.files[0] != r.path {
		r.removeOldest()
	}
}

// removeOldest 删除并忘记最老的日志文件。
func (r *rollingFile) removeOldest() {
	_ = os.Remove(r.files[0]) // 尽力清理：文件可能已被运维删掉，删除失败不影响继续写日志
	r.files = r.files[1:]
}

// fileDay 返回日志文件名里日期对应的天序；名字不是「YYYY-MM-DD…」开头时返回 0，即当作最老的文件。
func fileDay(path string) int64 {
	name := filepath.Base(path)
	if len(name) < len(logDateLayout) {
		return 0
	}
	t, err := time.ParseInLocation(logDateLayout, name[:len(logDateLayout)], time.Local)
	if err != nil {
		return 0
	}
	return dayNumber(t)
}

// Close 关闭当前日志文件。
func (r *rollingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file == nil {
		return nil
	}
	err := r.file.Close()
	r.file = nil
	return err
}
