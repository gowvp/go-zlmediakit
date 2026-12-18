package hls

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// segmentNames 从 m3u8 文本里取出切片名（去掉 ?参数）。
func segmentNames(index string) []string {
	var out []string
	for line := range strings.Lines(index) {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			name, _, _ := strings.Cut(line, "?")
			out = append(out, name)
		}
	}
	return out
}

// TestRecorder_Factory 工厂创建的输出既是 media.Output，又能回头找 Muxer。
func TestRecorder_Factory(t *testing.T) {
	te := newTestEnv(t, nil)
	out := te.Factory()(tupleOf("live", "s"), te.option())
	if _, ok := out.(*Recorder); !ok {
		t.Fatalf("工厂返回 %T", out)
	}
	if _, ok := out.(media.MuxerAttacher); !ok {
		t.Fatal("HLS 输出应能挂到 Muxer 上")
	}
	if !out.IsEnabled() || out.ReaderCount() != 0 {
		t.Fatal("刚创建时应启用且没有观众")
	}
}

// TestRecorder_IndexPath m3u8 的磁盘路径：默认取 protocol.hls_save_path，转协议选项里的路径优先，
// 开了虚拟主机目录里多一层 vhost、切片地址后带 vhost 参数。
func TestRecorder_IndexPath(t *testing.T) {
	te := newTestEnv(t, nil)
	rec := te.newRecorder(tupleOf("live", "s"), te.option())
	if got, want := rec.indexPath(), te.root+"/hls_root/live/s/hls.m3u8"; got != want || rec.segmentParams() != "" {
		t.Fatalf("默认路径 %q 参数 %q", got, rec.segmentParams())
	}
	opt := te.option()
	opt.HLSSavePath = te.root + "/custom"
	if got := te.newRecorder(tupleOf("live", "s"), opt).indexPath(); got != te.root+"/custom/live/s/hls.m3u8" {
		t.Fatalf("选项里的路径 %q", got)
	}
	opt.HLSSavePath = ""
	if got := te.newRecorder(tupleOf("live", "s"), opt).indexPath(); got != te.root+"/hls_root/live/s/hls.m3u8" {
		t.Fatalf("选项为空时应回到配置里的默认路径 %q", got)
	}

	vh := newTestEnv(t, map[string]string{"general.enableVhost": "1"})
	rec = vh.newRecorder(media.MediaTuple{Vhost: "v.example", App: "live", Stream: "s"}, vh.option())
	if got := rec.indexPath(); got != vh.root+"/hls_root/v.example/live/s/hls.m3u8" || rec.segmentParams() != "vhost=v.example" {
		t.Fatalf("虚拟主机路径 %q 参数 %q", got, rec.segmentParams())
	}
}

// TestRecorder_LiveFlow 直播主流程：切片和索引同时落盘和进内存，第一份索引写出后 hls 流登记；
// 关闭时索引带 ENDLIST、流注销，文件在 deleteDelaySec 之后才删。
func TestRecorder_LiveFlow(t *testing.T) {
	te := newTestEnv(t, nil)
	rec := te.newRecorderFor(t, "live", "s", te.option())
	dir := te.streamDir("live", "s")
	if te.Registry.Find(schemaHLS, media.DefaultVhost, "live", "s") != nil {
		t.Fatal("还没有索引时 hls 流不该登记")
	}
	feedVideo(rec, 0, 70, 10, 100)
	index := rec.media.Index()
	names := segmentNames(index)
	if len(names) != 3 || strings.Contains(index, "ENDLIST") || readText(t, dir+"/hls.m3u8") != index {
		t.Fatalf("运行中的索引（应有 3 个切片，磁盘和内存一致）：\n%s", index)
	}
	if te.Registry.Find(schemaHLS, media.DefaultVhost, "live", "s") == nil {
		t.Fatal("第一份索引写出后 hls 流应登记")
	}
	if fileSize(dir+"/"+names[0]) == 0 || rec.media.src.TotalBytes(media.TrackVideo) == 0 {
		t.Fatal("已收尾的切片应有内容，流量应已统计")
	}

	rec.Close()
	if rec.media.Index() != "" || te.Registry.Find(schemaHLS, media.DefaultVhost, "live", "s") != nil {
		t.Fatal("关闭后内存里的索引应清空、流应注销")
	}
	if got := readText(t, dir+"/hls.m3u8"); !strings.HasSuffix(got, "#EXT-X-ENDLIST\n") || len(segmentNames(got)) != 3 {
		t.Fatalf("关闭后磁盘上的最后一份索引：\n%s", got)
	}
	if d := te.timers.delays(); len(d) != 1 || d[0] != 10*time.Second {
		t.Fatalf("应登记 deleteDelaySec 的延迟删除：%v", d)
	}
	te.timers.fireAll()
	if exists(dir) {
		t.Fatal("延迟到了之后整个流目录应被清掉")
	}
}

// TestRecorder_CloseIdempotent 重复关闭安全；关闭后不再接受轨道和帧；TS 不支持的编码被拒绝。
func TestRecorder_CloseIdempotent(t *testing.T) {
	te := newTestEnv(t, nil)
	rec := te.newRecorder(tupleOf("live", "s"), te.option())
	if rec.AddTrack(fakeTrack{codec: media.CodecL16}) {
		t.Fatal("TS 不支持 L16，应拒绝")
	}
	if !rec.AddTrack(fakeTrack{codec: media.CodecH264}) {
		t.Fatal("H.264 应接受")
	}
	rec.AddTrackCompleted()
	rec.Close()
	rec.Close()
	if rec.AddTrack(fakeTrack{codec: media.CodecAAC}) || rec.InputFrame(h264Frame(nalIDR, 0)) {
		t.Fatal("关闭后不该再接受轨道和帧")
	}
	rec.ResetTracks()
}

// TestRecorder_Demand 按需生成：没人看时停止处理帧，并在下一帧到来时先清掉旧的切片和索引；有人看之后恢复。
func TestRecorder_Demand(t *testing.T) {
	te := newTestEnv(t, nil)
	opt := te.option()
	opt.HLSDemand = true
	rec := te.newRecorderFor(t, "live", "s", opt)
	feedVideo(rec, 0, 30, 10, 100)
	if rec.media.Index() == "" || !exists(rec.indexPath()) {
		t.Fatal("有人看（还没人离开）时应正常生成")
	}
	rec.onReaderChanged(0)
	if !rec.IsEnabled() {
		t.Fatal("旧缓存还没清时应保持启用，好让下一帧触发清理")
	}
	if rec.InputFrame(h264Frame(nalP, 3000)) {
		t.Fatal("没人看时不该处理帧")
	}
	if rec.media.Index() != "" || exists(rec.indexPath()) || rec.IsEnabled() {
		t.Fatal("下一帧到来时应清掉旧索引和文件，并停止启用")
	}
	rec.onReaderChanged(1)
	if !rec.InputFrame(h264Frame(nalIDR, 4000)) {
		t.Fatal("有人看之后应恢复处理")
	}
}

// TestRecorder_VODKeepsFiles segNum 为 0 是点播：关闭时不删文件，当前小时目录写出 vod.m3u8，索引是 EVENT 类型并带 ENDLIST。
func TestRecorder_VODKeepsFiles(t *testing.T) {
	te := newTestEnv(t, map[string]string{"hls.segNum": "0"})
	rec := te.newRecorderFor(t, "live", "s", te.option())
	feedVideo(rec, 0, 70, 10, 100)
	rec.Close()
	dir := te.streamDir("live", "s")
	if len(te.timers.delays()) != 0 {
		t.Fatal("点播不该登记删除任务")
	}
	index := readText(t, dir+"/hls.m3u8")
	if !strings.Contains(index, "#EXT-X-PLAYLIST-TYPE:EVENT") || !strings.HasSuffix(index, "#EXT-X-ENDLIST\n") || len(segmentNames(index)) != 4 {
		t.Fatalf("点播索引：\n%s", index)
	}
	vod := readText(t, dir+"/2026-12-18/23/vod.m3u8")
	if want := []string{"28-06_0.ts", "28-06_1.ts", "28-06_2.ts", "28-06_3.ts"}; !slices.Equal(segmentNames(vod), want) {
		t.Fatalf("vod.m3u8 的切片 %v，期望 %v", segmentNames(vod), want)
	}
}

// TestRecorder_SegKeep segKeep 一直保留：索引窗口照常只列最近 3 个，但关闭时不删文件，并写出 vod.m3u8。
func TestRecorder_SegKeep(t *testing.T) {
	te := newTestEnv(t, map[string]string{"hls.segKeep": "1"})
	rec := te.newRecorderFor(t, "live", "s", te.option())
	feedVideo(rec, 0, 70, 10, 100)
	rec.Close()
	dir := te.streamDir("live", "s")
	if len(te.timers.delays()) != 0 || len(segmentNames(readText(t, dir+"/hls.m3u8"))) != 3 {
		t.Fatal("一直保留时不删文件，索引窗口仍是 3 个切片")
	}
	if got := len(segmentNames(readText(t, dir+"/2026-12-18/23/vod.m3u8"))); got != 4 {
		t.Fatalf("vod.m3u8 应列出全部 4 个切片：%d", got)
	}
}

// TestRecorder_RecordTs 开了 broadcastRecordTs，每个切片完成时异步发 on_record_ts；没有 Hook 对象时不出错。
func TestRecorder_RecordTs(t *testing.T) {
	te := newTestEnv(t, map[string]string{"hls.broadcastRecordTs": "1"})
	rec := te.newRecorderFor(t, "live", "s", te.option())
	feedVideo(rec, 0, 70, 10, 100)
	rec.Close()
	eventually(t, "4 个切片的录制通知", func() bool { return te.hooks.recordCount() == 4 })
	te.hooks.mu.Lock()
	var urls []string
	for _, r := range te.hooks.records {
		urls = append(urls, r.URL)
		if r.Tuple.App != "live" || r.Tuple.Stream != "s" || r.TimeLen <= 0 {
			t.Errorf("录制信息 %+v", r)
		}
	}
	te.hooks.mu.Unlock()
	slices.Sort(urls)
	if urls[0] != "live/s/2026-12-18/23/28-06_0.ts" || urls[3] != "live/s/2026-12-18/23/28-06_3.ts" {
		t.Fatalf("录制通知的地址 %v", urls)
	}

	quiet := newTestEnv(t, map[string]string{"hls.broadcastRecordTs": "1"})
	quiet.Hooks = nil
	r2 := quiet.newRecorderFor(t, "live", "s", quiet.option())
	feedVideo(r2, 0, 30, 10, 100)
	r2.Close()
}

// TestRecorder_StaleFilesRemovedOnCreate 创建输出时清掉上一次运行残留的索引，播放器不会读到旧流的 m3u8。
func TestRecorder_StaleFilesRemovedOnCreate(t *testing.T) {
	te := newTestEnv(t, nil)
	dir := te.streamDir("live", "s")
	for _, name := range []string{"/hls.m3u8", "/hls_delay.m3u8"} {
		if err := writeFile(dir+name, []byte("旧")); err != nil {
			t.Fatal(err)
		}
	}
	te.newRecorder(tupleOf("live", "s"), te.option())
	if exists(dir+"/hls.m3u8") || exists(dir+"/hls_delay.m3u8") {
		t.Fatal("残留的索引应被清掉")
	}
}

// TestRecorder_ResetTracks 轨道重置时当前切片收尾，之后可以重新加轨道。
func TestRecorder_ResetTracks(t *testing.T) {
	te := newTestEnv(t, nil)
	rec := te.newRecorderFor(t, "live", "s", te.option())
	feedVideo(rec, 0, 15, 10, 100)
	if rec.mk.lastFileName == "" {
		t.Fatal("应有正在写的切片")
	}
	rec.ResetTracks()
	if rec.mk.lastFileName != "" || len(rec.mux.tracks) != 0 {
		t.Fatal("重置后切片应收尾、轨道应清空")
	}
	if !rec.AddTrack(fakeTrack{codec: media.CodecH264}) {
		t.Fatal("重置后应能重新加轨道")
	}
}

// TestRecorder_ReaderCount 观看人数取自 hls 流自己的统计。
func TestRecorder_ReaderCount(t *testing.T) {
	te := newTestEnv(t, nil)
	rec := te.newRecorder(tupleOf("live", "s"), te.option())
	rec.media.src.AddReader()
	if rec.ReaderCount() != 1 {
		t.Fatalf("观看人数 %d", rec.ReaderCount())
	}
	rec.media.src.RemoveReader()
	if rec.ReaderCount() != 0 {
		t.Fatalf("观看人数 %d", rec.ReaderCount())
	}
}

// TestRecorder_SegDelayWritesBothIndexes 配了 segDelay 时同时写延迟索引，延迟索引不进内存。
func TestRecorder_SegDelayWritesBothIndexes(t *testing.T) {
	te := newTestEnv(t, map[string]string{"hls.segDelay": "2"})
	rec := te.newRecorderFor(t, "live", "s", te.option())
	feedVideo(rec, 0, 70, 10, 100)
	dir := te.streamDir("live", "s")
	if got := len(segmentNames(readText(t, dir+"/hls_delay.m3u8"))); got != 3 {
		t.Fatalf("延迟索引应有 3 个切片（共切出 3 个已收尾）：%d", got)
	}
	if strings.Contains(rec.media.Index(), "hls_delay") {
		t.Fatal("内存里放的是普通索引")
	}
	rec.Close()
}
