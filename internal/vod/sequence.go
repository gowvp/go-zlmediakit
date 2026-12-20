package vod

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// 官方镜像的断言文本会原样返回给管理接口。
const emptySequence = "Assertion failed: (!_demuxers.empty()), function openMP4, file /opt/media/ZLMediaKit/src/Record/MP4Demuxer.cpp, line 223."

// moviePaths 显式列表保留顺序和重复项，目录递归收集非隐藏文件后按完整路径排序，耗时 O(n log n)。
func moviePaths(path string) ([]string, error) {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return strings.FieldsFunc(path, func(c rune) bool { return c == ';' }), nil
	}
	var paths []string
	err = filepath.WalkDir(path, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name != path && strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() && strings.HasSuffix(name, ".mp4") {
			paths = append(paths, filepath.ToSlash(name))
		}
		return nil
	})
	slices.Sort(paths)
	return paths, err
}

// openMovie 先完成所有文件的索引，避免失败后留下已发布的半条流。合并时间与样本总数成正比。
func openMovie(path string) (*movie, error) {
	paths, err := moviePaths(path)
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, errors.New(emptySequence)
	}
	m, err := openFile(paths[0])
	if err != nil {
		return nil, err
	}
	for _, name := range paths[1:] {
		next, err := openFile(name)
		if err != nil {
			m.closeFiles()
			return nil, err
		}
		m.extra = append(m.extra, next.file)
		offset := time.Duration(m.duration) * time.Millisecond
		for _, s := range next.samples {
			field := "videocodecid"
			if s.codec == aac {
				field = "audiocodecid"
			}
			if m.meta[field] != float64(s.codec) {
				continue
			}
			s.dts += offset
			if s.codec != aac && !s.IsNonSyncSample {
				m.keys = append(m.keys, len(m.samples))
			}
			m.samples = append(m.samples, s)
		}
		m.duration += next.duration
	}
	m.meta["duration"] = float64(m.duration) / 1000
	return m, nil
}

// closeFiles 一起释放首段和后续文件，失败、中止与自然结束共用这条路径，耗时 O(文件数)。
func (m *movie) closeFiles() {
	_ = m.file.Close() // 尽力清理：释放首段文件
	for _, f := range m.extra {
		_ = f.Close() // 尽力清理：释放后续文件
	}
}
