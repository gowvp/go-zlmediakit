package hls

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/hook"
)

// liveSettings 是 config.ini 默认值对应的直播设置：2 秒一片、保留 3 片、多留 5 片、写缓冲 64KB、结束后 10 秒删文件。
func liveSettings() Settings {
	return Settings{SegDuration: 2, SegNumber: 3, SegRetain: 5, FileBufSize: 1 << 16, DeleteDelay: 10 * time.Second}
}

// newTestFileSink 创建指向临时目录的输出端（流目录见 testEnv.streamDir）。
func newTestFileSink(t *testing.T, te *testEnv, set Settings, params string) *fileSink {
	t.Helper()
	dir := te.streamDir("live", "s")
	return newFileSink(te.Env, set, tupleOf("live", "s"), dir+"/hls.m3u8", params)
}

// exists 返回文件或目录是否存在。
func exists(p string) bool {
	_, err := os.Stat(filepath.FromSlash(p))
	return err == nil
}

// readText 读文件内容，失败让测试失败。
func readText(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.FromSlash(p))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestDelayPath 延迟索引的路径是把第一个 .m3u8 换成 _delay.m3u8；没有 .m3u8 时原样返回。
func TestDelayPath(t *testing.T) {
	cases := map[string]string{
		"/r/live/s/hls.m3u8": "/r/live/s/hls_delay.m3u8",
		"/r/a.m3u8/b.m3u8":   "/r/a_delay.m3u8",
		"/r/live/s/index":    "/r/live/s/index",
	}
	for in, want := range cases {
		if got := delayPath(in); got != want {
			t.Errorf("delayPath(%q) = %q，期望 %q", in, got, want)
		}
	}
}

// TestParentDir 上一级目录以 / 结尾；已经没有 / 时返回空串；结尾的 / 先忽略。
func TestParentDir(t *testing.T) {
	cases := map[string]string{"/a/b/c.ts": "/a/b/", "/a/b/": "/a/", "/a": "/", "a": ""}
	for in, want := range cases {
		if got := parentDir(in); got != want {
			t.Errorf("parentDir(%q) = %q，期望 %q", in, got, want)
		}
	}
}

// TestFileSink_OpenSegmentNames 切片名是「日期/小时/分-秒_序号.ts」，有参数时后面接 ?参数；
// 文件马上创建，录制信息同步更新。
func TestFileSink_OpenSegmentNames(t *testing.T) {
	te := newTestEnv(t, nil)
	f := newTestFileSink(t, te, liveSettings(), "vhost=v")
	dir := te.streamDir("live", "s")
	name := f.openSegment(0)
	if name != "2026-12-18/23/28-06_0.ts?vhost=v" {
		t.Fatalf("切片名 = %q", name)
	}
	p := dir + "/2026-12-18/23/28-06_0.ts"
	if !exists(p) || f.segPaths[0] != p {
		t.Fatalf("切片文件 %s 应已创建并登记：%v", p, f.segPaths)
	}
	info := f.info
	if info.FileName != "2026-12-18/23/28-06_0.ts" || info.FilePath != p || info.Folder != dir ||
		info.URL != "live/s/2026-12-18/23/28-06_0.ts" || info.StartTime != uint64(te.clock.now().Unix()) {
		t.Fatalf("录制信息 = %+v", info)
	}
}

// TestFileSink_BufferedUntilClose 开了写缓冲时，缓冲没写满之前磁盘上的切片是空的，关闭后才有内容；
// 缓冲大小为 0 时每次写都直接落盘。
func TestFileSink_BufferedUntilClose(t *testing.T) {
	te := newTestEnv(t, nil)
	f := newTestFileSink(t, te, liveSettings(), "")
	dir := te.streamDir("live", "s")
	f.openSegment(0)
	f.writeSegment([]byte("hello"))
	p := dir + "/2026-12-18/23/28-06_0.ts"
	if got := fileSize(p); got != 0 {
		t.Fatalf("缓冲未满时文件应是空的，实际 %d 字节", got)
	}
	f.closeFile()
	if got := readText(t, p); got != "hello" {
		t.Fatalf("关闭后内容 = %q", got)
	}

	set := liveSettings()
	set.FileBufSize = 0
	f = newTestFileSink(t, te, set, "")
	f.openSegment(1)
	f.writeSegment([]byte("direct"))
	if got := fileSize(dir + "/2026-12-18/23/28-06_1.ts"); got != 6 {
		t.Fatalf("无缓冲时应直接落盘，实际 %d 字节", got)
	}
	f.closeFile()
}

// TestFileSink_CreateFailure 创建不了目录时只记日志：文件对象为空，写数据只统计字节，收尾不出错。
func TestFileSink_CreateFailure(t *testing.T) {
	te := newTestEnv(t, nil)
	if err := os.WriteFile(filepath.Join(te.root, "hls_root"), []byte("挡住目录"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newTestFileSink(t, te, liveSettings(), "")
	var counted int
	f.onSegBytes = func(n int) { counted += n }
	f.openSegment(0)
	if f.file != nil || f.buf != nil {
		t.Fatal("创建失败时不该有文件对象")
	}
	f.writeSegment([]byte("abc"))
	f.flushSegment(1000, "")
	if counted != 3 {
		t.Fatalf("没有文件时仍应统计字节：%d", counted)
	}
}

// TestFileSink_RecordTsInfo 开了 broadcastRecordTs，切片关闭时给出录制信息：时长（秒，单精度）、文件大小、文件名；
// 没开时不通知。直播时文件名带日期和小时目录。
func TestFileSink_RecordTsInfo(t *testing.T) {
	te := newTestEnv(t, nil)
	set := liveSettings()
	f := newTestFileSink(t, te, set, "")
	dir := te.streamDir("live", "s")
	var got []hook.RecordInfo
	f.onRecord = func(info hook.RecordInfo) { got = append(got, info) }
	f.openSegment(0)
	f.writeSegment(make([]byte, 100))
	f.flushSegment(2870, "")
	if len(got) != 0 {
		t.Fatal("没开 broadcastRecordTs 不该通知")
	}

	f.set.BroadcastRecordTs = true
	f.openSegment(1)
	f.writeSegment(make([]byte, 100))
	f.flushSegment(2870, "")
	if len(got) != 1 {
		t.Fatalf("应通知一次：%d", len(got))
	}
	info := got[0]
	if info.TimeLen != float32(2.87) || info.FileSize != 100 || info.FileName != "2026-12-18/23/28-06_1.ts" ||
		info.FilePath != dir+"/2026-12-18/23/28-06_1.ts" || info.URL != "live/s/2026-12-18/23/28-06_1.ts" {
		t.Fatalf("录制信息 = %+v", info)
	}
}

// TestFileSink_RecordTsInfoVOD 点播（或一直保留）时，切片关闭后文件名先去掉目录前缀再通知（官方版的行为），
// url 仍带完整的目录。
func TestFileSink_RecordTsInfoVOD(t *testing.T) {
	te := newTestEnv(t, nil)
	set := liveSettings()
	set.SegNumber = 0
	set.BroadcastRecordTs = true
	f := newTestFileSink(t, te, set, "")
	var got []hook.RecordInfo
	f.onRecord = func(info hook.RecordInfo) { got = append(got, info) }
	f.openSegment(0)
	f.flushSegment(1500, "2026-12-18T15:28:06.000Z")
	if len(got) != 1 || got[0].FileName != "28-06_0.ts" || got[0].URL != "live/s/2026-12-18/23/28-06_0.ts" {
		t.Fatalf("点播录制信息 = %+v", got)
	}
	if len(f.curDirSegs) != 1 || f.curDirSegs[0].name != "28-06_0.ts" || f.curDirSegs[0].dateTime == "" {
		t.Fatalf("当前目录的切片表 = %+v", f.curDirSegs)
	}
}

// TestFileSink_VODHourlyIndex 点播时每个小时目录生成一份带 ENDLIST 的完整索引：跨小时开新切片时写上一个目录的，
// 目录里没有切片时不写。
func TestFileSink_VODHourlyIndex(t *testing.T) {
	te := newTestEnv(t, nil)
	set := liveSettings()
	set.SegNumber = 0
	f := newTestFileSink(t, te, set, "")
	dir := te.streamDir("live", "s")
	f.openSegment(0)
	f.flushSegment(2000, "2026-12-18T15:28:06.000Z")
	te.clock.advance(time.Hour)
	f.openSegment(1)
	want := "#EXTM3U\n#EXT-X-VERSION:4\n#EXT-X-ALLOW-CACHE:YES\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:0\n" +
		"#EXT-X-PROGRAM-DATE-TIME:2026-12-18T15:28:06.000Z\n#EXTINF:2,\n28-06_0.ts\n#EXT-X-ENDLIST\n"
	if got := readText(t, dir+"/2026-12-18/23/vod.m3u8"); got != want {
		t.Fatalf("上一个小时的点播索引：\n%q\n期望：\n%q", got, want)
	}
	if len(f.curDirSegs) != 0 {
		t.Fatal("写出索引后切片表应清空")
	}
	f.saveCurrentDir() // 新目录里还没有收尾的切片，什么也不写
	if exists(dir + "/2026-12-19/00/vod.m3u8") {
		t.Fatal("没有切片的目录不该生成索引")
	}
	f.flushSegment(1000, "")
	f.saveCurrentDir()
	if got := readText(t, dir+"/2026-12-19/00/vod.m3u8"); !strings.Contains(got, "#EXTINF:1,\n28-06_1.ts\n") {
		t.Fatalf("新小时的点播索引 = %q", got)
	}
}

// TestFileSink_DelSegment 删除切片文件，目录因此变空时一路往上清掉；不认识的序号什么也不做。
func TestFileSink_DelSegment(t *testing.T) {
	te := newTestEnv(t, nil)
	f := newTestFileSink(t, te, liveSettings(), "")
	dir := te.streamDir("live", "s")
	f.openSegment(0)
	f.closeFile()
	f.openSegment(1)
	f.closeFile()
	f.delSegment(99)
	if len(f.segPaths) != 2 {
		t.Fatal("不认识的序号不该影响已登记的切片")
	}
	f.delSegment(0)
	if exists(dir+"/2026-12-18/23/28-06_0.ts") || !exists(dir+"/2026-12-18/23/28-06_1.ts") {
		t.Fatal("只应删掉序号 0 的切片")
	}
	f.delSegment(1)
	if exists(te.root+"/hls_root") || !exists(te.root+"/keep.txt") {
		t.Fatal("切片删光后空目录应一路清到根目录，根目录里的其他文件还在")
	}
}

// TestFileSink_RemoveFiles 直播结束清理：配了延迟就登记定时任务，到时候才删；立即模式或没有延迟时马上删。
func TestFileSink_RemoveFiles(t *testing.T) {
	te := newTestEnv(t, nil)
	f := newTestFileSink(t, te, liveSettings(), "")
	dir := te.streamDir("live", "s")
	f.openSegment(0)
	f.closeFile()
	f.writeIndex("#EXTM3U\n", false)
	f.writeIndex("#EXTM3U\n", true)
	list := f.pendingFiles()
	want := []string{dir + "/hls.m3u8", dir + "/hls_delay.m3u8", dir + "/2026-12-18/23/28-06_0.ts"}
	if !slices.Equal(list, want) {
		t.Fatalf("待清理文件 %v，期望 %v", list, want)
	}
	f.removeFiles(list, false)
	if d := te.timers.delays(); len(d) != 1 || d[0] != 10*time.Second {
		t.Fatalf("应登记一个 10 秒的延迟任务：%v", d)
	}
	if !exists(list[0]) {
		t.Fatal("延迟到之前文件还在")
	}
	te.timers.fireAll()
	for _, p := range list {
		if exists(p) {
			t.Fatalf("延迟到了之后 %s 应被删除", p)
		}
	}
}

// TestFileSink_RemoveFilesImmediately immediately 为真，或者 deleteDelaySec 为 0 时，不登记任务，直接删除。
func TestFileSink_RemoveFilesImmediately(t *testing.T) {
	te := newTestEnv(t, nil)
	f := newTestFileSink(t, te, liveSettings(), "")
	dir := te.streamDir("live", "s")
	f.writeIndex("#EXTM3U\n", false)
	f.removeFiles(f.pendingFiles(), true)
	if exists(dir+"/hls.m3u8") || len(te.timers.delays()) != 0 {
		t.Fatal("立即模式应直接删除，不登记任务")
	}
	f.set.DeleteDelay = 0
	f.writeIndex("#EXTM3U\n", false)
	f.removeFiles(f.pendingFiles(), false)
	if exists(dir+"/hls.m3u8") || len(te.timers.delays()) != 0 {
		t.Fatal("没有延迟配置时应直接删除")
	}
}

// TestFileSink_WriteIndex 非延迟索引写成功后交给内存里的流；延迟索引只写文件；写失败时不交给内存。
func TestFileSink_WriteIndex(t *testing.T) {
	te := newTestEnv(t, nil)
	f := newTestFileSink(t, te, liveSettings(), "")
	dir := te.streamDir("live", "s")
	var texts []string
	f.onIndex = func(text string) { texts = append(texts, text) }
	f.writeIndex("A", false)
	f.writeIndex("B", true)
	if !slices.Equal(texts, []string{"A"}) || readText(t, dir+"/hls.m3u8") != "A" || readText(t, dir+"/hls_delay.m3u8") != "B" {
		t.Fatalf("交给内存的文本 %v", texts)
	}

	if err := os.RemoveAll(filepath.FromSlash(te.root + "/hls_root")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(te.root, "hls_root"), []byte("挡住目录"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.writeIndex("C", false)
	if len(texts) != 1 {
		t.Fatalf("写文件失败时不该交给内存：%v", texts)
	}
}

// TestFileSink_Reset reset 关闭当前切片并忘掉所有已登记的切片。
func TestFileSink_Reset(t *testing.T) {
	te := newTestEnv(t, nil)
	f := newTestFileSink(t, te, liveSettings(), "")
	f.openSegment(0)
	f.reset()
	if f.file != nil || len(f.segPaths) != 0 {
		t.Fatalf("reset 之后不该有打开的文件和登记的切片：%v", f.segPaths)
	}
}

// TestDeleteEmptyDirs 删空目录一路往上，遇到非空目录就停；不存在的目录什么也不做。
func TestDeleteEmptyDirs(t *testing.T) {
	root := filepath.ToSlash(t.TempDir())
	if err := os.MkdirAll(filepath.FromSlash(root+"/a/b/c"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.FromSlash(root+"/a/keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	deleteEmptyDirs(root + "/a/b/c/")
	if exists(root+"/a/b") || !exists(root+"/a") {
		t.Fatal("应删掉 c 和 b，停在放了文件的 a")
	}
	deleteEmptyDirs(root + "/nope/")
	deleteEmptyDirs("")
}

// TestFileSize 文件大小；打不开的返回 0。
func TestFileSize(t *testing.T) {
	p := filepath.ToSlash(filepath.Join(t.TempDir(), "f"))
	if err := os.WriteFile(filepath.FromSlash(p), []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	if fileSize(p) != 5 || fileSize(p+".none") != 0 {
		t.Fatal("文件大小不对")
	}
}

// TestDeleteEmptyDirs_PastSaveRoot 保存根目录里最后一路流清完之后，保存根目录自己也会被删掉，
// 一直删到遇到非空的上级为止，和官方版一样。
func TestDeleteEmptyDirs_PastSaveRoot(t *testing.T) {
	base := filepath.ToSlash(t.TempDir())
	if err := os.WriteFile(filepath.FromSlash(base+"/keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.FromSlash(base+"/hls_root/live/s/2026-12-18/23"), 0o750); err != nil {
		t.Fatal(err)
	}
	deleteEmptyDirs(base + "/hls_root/live/s/2026-12-18/23/")
	if exists(base+"/hls_root") || !exists(base+"/keep") {
		t.Fatal("保存根目录变空后应一起删掉，停在放了文件的上级")
	}
}

// TestFileSink_OpenFileFailure 目录建得出来、文件路径上却已经有同名目录时，文件打不开：只记日志，不留文件对象。
func TestFileSink_OpenFileFailure(t *testing.T) {
	te := newTestEnv(t, nil)
	f := newTestFileSink(t, te, liveSettings(), "")
	clash := te.streamDir("live", "s") + "/clash.ts"
	if err := os.MkdirAll(filepath.FromSlash(clash), 0o750); err != nil {
		t.Fatal(err)
	}
	if fp, buf := f.create(clash, 0); fp != nil || buf != nil {
		t.Fatal("路径上是目录，不该创建出文件对象")
	}
}

// TestFileSink_WriteErrors 底层文件已经被关掉时（比如磁盘出了问题），写数据、刷缓冲、关闭文件都只记日志，
// 不崩溃，收尾后文件对象清空；带缓冲和不带缓冲各走一遍。
func TestFileSink_WriteErrors(t *testing.T) {
	for _, bufSize := range []int{16, 0} {
		te := newTestEnv(t, nil)
		set := liveSettings()
		set.FileBufSize = bufSize
		f := newTestFileSink(t, te, set, "")
		f.openSegment(0)
		if err := f.file.Close(); err != nil {
			t.Fatal(err)
		}
		f.writeSegment([]byte(strings.Repeat("x", 64)))
		f.closeFile()
		if f.file != nil || f.buf != nil {
			t.Fatalf("缓冲 %d：收尾后文件对象应清空", bufSize)
		}
	}
}

// TestFileSink_SaveCurrentDirFailure 点播索引写不进去（目录被同名文件挡住）时只记日志，当前目录的切片表照样清掉，
// 不会带到下一个目录的索引里。
func TestFileSink_SaveCurrentDirFailure(t *testing.T) {
	te := newTestEnv(t, nil)
	if err := os.WriteFile(filepath.Join(te.root, "hls_root"), []byte("挡住目录"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newTestFileSink(t, te, liveSettings(), "")
	f.curDir = "2026-12-18/23/"
	f.curDirSegs = []segment{{durationMs: 2000, name: "28-06_0.ts"}}
	f.saveCurrentDir()
	if f.curDirSegs != nil {
		t.Fatal("写失败也应清掉切片表")
	}
}
