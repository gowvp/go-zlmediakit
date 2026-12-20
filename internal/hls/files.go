package hls

import (
	"bufio"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// dirMode 和 fileMode 是创建目录和文件的权限（再按 umask 收窄），和官方创建文件时用的一致。
	dirMode  = 0o777
	fileMode = 0o666
	// delaySuffix 是延迟窗口索引文件名在 hls 前缀之后的后缀：hls.m3u8 对应 hls_delay.m3u8。
	delaySuffix = "_delay.m3u8"
	// m3u8Ext 是索引文件的扩展名，用来在保存路径里找延迟索引的位置。
	m3u8Ext = ".m3u8"
	// vodIndexName 是点播（或一直保留）时每个小时目录里生成的完整索引的文件名。
	vodIndexName = "vod.m3u8"
	// vodFMP4Name 隔离两种封装在同一小时下的索引。
	vodFMP4Name = "vod.fmp4.m3u8"
	// segmentExt 是 TS 切片的扩展名。
	segmentExt = ".ts"
	// fmp4Ext 与独立索引里的媒体段扩展名一致。
	fmp4Ext = ".mp4"
	// dashName 是同一路 fMP4 的第二份清单，清理时跟随同一批分片。
	dashName = "dash.mpd"
	// 给日期、序号和目录预留空间，避免配置后缀过长导致创建文件失败。
	maxExtLength = 128
	// dateLayout、hourLayout、timeLayout 是切片目录和文件名里的时间格式（本地时间）：日期目录、小时目录、分秒。
	dateLayout = "2006-01-02"
	hourLayout = "15"
	timeLayout = "04-05"
	// vhostParam 是启用虚拟主机时附在切片地址后面的参数名。
	vhostParam = "vhost"
)

// fileSink 是切片器的输出端：把 TS 或 fMP4 切片写进磁盘，写 m3u8 索引文件，按窗口删除过期切片，
// 点播时按小时目录生成 vod.m3u8，并在切片关闭时给出录制通知。规则对应官方 HlsMakerImp。
// 它不是并发安全的，由 Recorder 持锁串行调用。
type fileSink struct {
	set    Settings
	env    *Env
	live   bool
	keep   bool
	params string

	prefix    string // 流目录：m3u8 所在目录，不带结尾的 /
	pathHLS   string
	pathDelay string

	file        *os.File
	buf         *bufio.Writer
	segPaths    map[uint64]string // 直播时记录每个还没删的切片文件
	curDir      string            // 点播或一直保留时，当前所在的「日期/小时/」目录
	curDirSegs  []segment
	initSegment []byte
	info        hook.RecordInfo

	// onIndex 在非延迟的索引写出后调用，把文本交给内存里的流；onSegBytes 在写切片数据后统计字节；
	// onRecord 在切片关闭后发录制通知。三个都可以为空。
	onIndex    func(text string)
	onSegBytes func(n int)
	onRecord   func(info hook.RecordInfo)
}

// newFileSink 创建输出端。m3u8Path 是索引文件的绝对路径，params 是附在每个切片地址后面的参数。
func newFileSink(env *Env, set Settings, tuple media.MediaTuple, m3u8Path, params string) *fileSink {
	prefix := m3u8Path
	if i := strings.LastIndex(m3u8Path, "/"); i >= 0 {
		prefix = m3u8Path[:i]
	}
	f := &fileSink{
		set: set, env: env, params: params,
		live: set.SegNumber != 0, keep: set.SegKeep,
		prefix: prefix, pathHLS: m3u8Path, pathDelay: delayPath(m3u8Path),
		segPaths: map[uint64]string{},
	}
	f.info.Tuple = tuple
	f.info.Folder = prefix
	return f
}

// delayPath 返回延迟窗口索引文件的路径：把第一个 .m3u8 换成 _delay.m3u8；路径里没有 .m3u8 时原样返回，和官方一致。
func delayPath(p string) string {
	if i := strings.Index(p, m3u8Ext); i >= 0 {
		return p[:i] + delaySuffix
	}
	return p
}

// segmentExtension 给没有点的后缀补点，禁止目录跳转、URL 控制符及同流 TS 文件重名。
// 对配置做一次线性检查，切片时直接使用处理好的值。
func segmentExtension(ext string) string {
	ext = strings.TrimPrefix(ext, ".")
	if ext == "" || len(ext) > maxExtLength || strings.EqualFold(ext, "ts") || strings.HasSuffix(ext, ".") {
		return fmp4Ext
	}
	for _, c := range ext {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return fmp4Ext
		}
	}
	return "." + ext
}

// openSegment 新开一个切片文件，返回写进 m3u8 的名字：日期目录/小时目录/分-秒_序号.ts，有参数时后面接 ?参数。
func (f *fileSink) openSegment(index uint64) string {
	now := f.env.now()
	dir := now.Format(dateLayout) + "/" + now.Format(hourLayout) + "/"
	ext := segmentExt
	if f.set.fmp4 {
		ext = f.set.FMP4SegExt
	}
	name := dir + now.Format(timeLayout) + "_" + strconv.FormatUint(index, 10) + ext
	path := f.prefix + "/" + name
	if f.live {
		f.segPaths[index] = path
	}
	if !f.live || f.keep {
		if f.curDir != "" && dir != f.curDir {
			f.saveCurrentDir()
		}
		f.curDir = dir
	}
	f.reusePath(path)
	f.file, f.buf = f.create(path, f.set.FileBufSize)
	f.info.StartTime = uint64(now.Unix())
	f.info.FileName = name
	f.info.FilePath = path
	f.info.URL = f.info.Tuple.App + "/" + f.info.Tuple.Stream + "/" + name
	if f.params == "" {
		return name
	}
	return name + "?" + f.params
}

// create 创建文件（连同缺的上级目录），bufSize 大于 0 时返回带缓冲的写入器：缓冲写满前文件里没有内容，
// 和官方的 stdio 全缓冲一致。创建失败只记日志，返回 nil，之后的写入被忽略。
func (f *fileSink) create(path string, bufSize int) (*os.File, *bufio.Writer) {
	if err := os.MkdirAll(filepath.Dir(filepath.FromSlash(path)), dirMode); err != nil {
		slog.Warn("创建 HLS 目录失败", "path", path, "err", err)
		return nil, nil
	}
	fp, err := os.OpenFile(filepath.FromSlash(path), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, fileMode)
	if err != nil {
		slog.Warn("创建 HLS 文件失败", "path", path, "err", err)
		return nil, nil
	}
	if bufSize <= 0 {
		return fp, nil
	}
	return fp, bufio.NewWriterSize(fp, bufSize)
}

// closeFile 把缓冲写进文件并关闭当前切片文件。
func (f *fileSink) closeFile() {
	if f.buf != nil {
		if err := f.buf.Flush(); err != nil {
			slog.Warn("写 HLS 切片失败", "path", f.info.FilePath, "err", err)
		}
	}
	if f.file != nil {
		if err := f.file.Close(); err != nil {
			slog.Warn("关闭 HLS 切片失败", "path", f.info.FilePath, "err", err)
		}
	}
	f.file, f.buf = nil, nil
}

// delSegment 删除序号为 index 的切片文件，并顺手清掉因此变空的目录；不认识的序号什么也不做。
func (f *fileSink) delSegment(index uint64) {
	p, ok := f.segPaths[index]
	if !ok {
		return
	}
	deleteFile(p, true)
	delete(f.segPaths, index)
}

// writeSegment 往当前切片追加数据，并统计字节数。没有打开的切片文件时只统计。
func (f *fileSink) writeSegment(data []byte) {
	if f.buf != nil {
		if _, err := f.buf.Write(data); err != nil {
			slog.Warn("写 HLS 切片失败", "path", f.info.FilePath, "err", err)
		}
	} else if f.file != nil {
		if _, err := f.file.Write(data); err != nil {
			slog.Warn("写 HLS 切片失败", "path", f.info.FilePath, "err", err)
		}
	}
	if f.onSegBytes != nil {
		f.onSegBytes(len(data))
	}
}

// writeIndex 写 m3u8 索引文件；非延迟的那一份写成功后交给内存里的流。
func (f *fileSink) writeIndex(text string, delay bool) {
	path := f.pathHLS
	if delay {
		path = f.pathDelay
	}
	f.reusePath(path)
	if err := writeFile(path, []byte(text)); err != nil {
		slog.Warn("创建 HLS 索引文件失败", "path", path, "err", err)
		return
	}
	if !delay && f.onIndex != nil {
		f.onIndex(text)
	}
}

// flushSegment 关闭当前切片文件。点播或一直保留时把它记入当前目录的切片表（名字去掉目录前缀）；
// 开了 hls.broadcastRecordTs 时发录制通知。dateTime 是这个切片的 EXT-X-PROGRAM-DATE-TIME。
func (f *fileSink) flushSegment(durationMs uint64, dateTime string) {
	f.closeFile()
	if !f.live || f.keep {
		if len(f.info.FileName) >= len(f.curDir) {
			f.info.FileName = f.info.FileName[len(f.curDir):]
		}
		f.curDirSegs = append(f.curDirSegs, segment{durationMs: int(durationMs), name: f.info.FileName, dateTime: dateTime})
	}
	if f.set.BroadcastRecordTs && f.onRecord != nil {
		f.info.TimeLen = float32(durationMs) / 1000
		f.info.FileSize = fileSize(f.info.FilePath)
		f.onRecord(f.info)
	}
}

// saveCurrentDir 把当前目录里的切片写成一份完整的 vod.m3u8（带 ENDLIST），点播和一直保留时每个小时目录一份。
func (f *fileSink) saveCurrentDir() {
	if f.curDir == "" || len(f.curDirSegs) == 0 {
		return
	}
	var sb strings.Builder
	name := vodIndexName
	if f.set.fmp4 {
		name = vodFMP4Name
		if err := writeFile(f.prefix+"/"+f.curDir+initName, f.initSegment); err != nil {
			slog.Warn("保存小时目录的初始化段失败", "dir", f.curDir, "err", err)
			f.curDirSegs = nil
			return
		}
		sb.WriteString("#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-ALLOW-CACHE:YES\n")
	} else {
		sb.WriteString("#EXTM3U\n#EXT-X-VERSION:4\n#EXT-X-ALLOW-CACHE:YES\n")
	}
	fmt.Fprintf(&sb, "#EXT-X-TARGETDURATION:%d\n#EXT-X-MEDIA-SEQUENCE:0\n", targetDuration(f.curDirSegs))
	if f.set.fmp4 {
		sb.WriteString("#EXT-X-MAP:URI=\"init.mp4\"\n")
	}
	writeSegments(&sb, f.curDirSegs)
	sb.WriteString("#EXT-X-ENDLIST\n")
	f.curDirSegs = nil
	if err := writeFile(f.prefix+"/"+f.curDir+name, []byte(sb.String())); err != nil {
		slog.Warn("创建 HLS 点播索引失败", "dir", f.curDir, "err", err)
	}
}

// pendingFiles 列出直播结束时要清理的文件：两份索引、没删的切片（按序号从小到大）。
func (f *fileSink) pendingFiles() []string {
	list := []string{f.pathHLS, f.pathDelay}
	if f.set.fmp4 {
		list = append(list, f.prefix+"/"+dashName)
	}
	for _, i := range slices.Sorted(maps.Keys(f.segPaths)) {
		list = append(list, f.segPaths[i])
	}
	return list
}

// removeFiles 删除 list 里的文件：没有延迟配置或 immediately 为真时马上删，否则过 DeleteDelay 再删，
// 好让播放器还能读到带 ENDLIST 的最后一份索引。
func (f *fileSink) removeFiles(list []string, immediately bool) {
	if f.set.DeleteDelay <= 0 || immediately {
		deleteFiles(list)
		return
	}
	if !f.set.fmp4 {
		f.env.afterFunc(f.set.DeleteDelay, func() { deleteFiles(list) })
		return
	}
	e := f.env
	e.cleanupMu.Lock()
	e.batch++
	id := e.batch
	if e.pending == nil {
		e.pending = make(map[string]uint64)
	}
	for _, path := range list {
		e.pending[path] = id
	}
	e.cleanupMu.Unlock()
	e.afterFunc(f.set.DeleteDelay, func() { e.expireFiles(id, list) })
}

// reusePath 在创建同名文件前撤销旧批次的删除，已开始的删除要等它结束再写入新文件。
func (f *fileSink) reusePath(path string) {
	if !f.set.fmp4 {
		return
	}
	f.env.cleanupMu.Lock()
	delete(f.env.pending, path)
	f.env.cleanupMu.Unlock()
}

// expireFiles 只删除仍属于本批次的文件。检查和删除共用锁，避免检查后才写出的新文件被误删。
// 按待清理的切片数线性处理，通常只有当前滑动窗口和保留的少量旧片。
func (e *Env) expireFiles(id uint64, list []string) {
	e.cleanupMu.Lock()
	defer e.cleanupMu.Unlock()
	var expired []string
	for _, path := range list {
		if e.pending[path] == id {
			delete(e.pending, path)
			expired = append(expired, path)
		}
	}
	deleteFiles(expired)
}

// reset 关闭当前切片并忘掉所有已登记的切片，用于清空缓存之后重新开始。
func (f *fileSink) reset() {
	f.closeFile()
	f.segPaths = map[uint64]string{}
}

// writeFile 创建（连同缺的上级目录）并整体写入一个文件。
func writeFile(path string, data []byte) error {
	p := filepath.FromSlash(path)
	if err := os.MkdirAll(filepath.Dir(p), dirMode); err != nil {
		return err
	}
	return os.WriteFile(p, data, fileMode)
}

// fileSize 返回文件大小，打不开返回 0。
func fileSize(path string) uint64 {
	fi, err := os.Stat(filepath.FromSlash(path))
	if err != nil {
		return 0
	}
	return uint64(fi.Size())
}

// deleteFiles 删除一批文件，再删掉最后一个文件所在的目录（变空的话）和一路往上变空的目录。
func deleteFiles(list []string) {
	for _, p := range list {
		deleteFile(p, false)
	}
	if len(list) > 0 {
		deleteEmptyDirs(parentDir(list[len(list)-1]))
	}
}

// deleteFile 删除一个文件；delEmptyDir 为真时顺手清理因此变空的目录。删除失败（比如本来就不存在）什么也不做。
func deleteFile(path string, delEmptyDir bool) {
	if err := os.Remove(filepath.FromSlash(path)); err != nil {
		return
	}
	if delEmptyDir {
		deleteEmptyDirs(parentDir(path))
	}
}

// deleteEmptyDirs 删除空目录 dir，再沿着上级一路删下去，遇到非空目录或不是目录就停。
// 不会停在保存根目录：和官方版一样，保存根目录乃至更上级的目录只要变空就一起删。
func deleteEmptyDirs(dir string) {
	for dir != "" {
		p := filepath.FromSlash(dir)
		entries, err := os.ReadDir(p)
		if err != nil || len(entries) > 0 {
			return
		}
		if err := os.Remove(p); err != nil {
			return
		}
		dir = parentDir(dir)
	}
}

// parentDir 返回上一级目录（结尾带 /）；已经没有 / 时返回空串。
func parentDir(p string) string {
	p = strings.TrimSuffix(p, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i+1]
	}
	return ""
}

// 编译期检查：fileSink 能作为切片器的输出端。
var _ makerSink = (*fileSink)(nil)
