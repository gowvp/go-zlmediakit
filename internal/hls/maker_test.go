package hls

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeSink 记录切片器对输出端的全部调用，用来检查切片、删除和索引文本。
type fakeSink struct {
	opened  []uint64
	deleted []uint64
	flushed []uint64
	bytes   int
	index   string // 最近一份非延迟索引
	delay   string // 最近一份延迟索引
	writes  int    // 索引写入次数（含延迟）
}

// openSegment 记录序号，返回固定格式的名字。
func (s *fakeSink) openSegment(index uint64) string {
	s.opened = append(s.opened, index)
	return fmt.Sprintf("seg_%d.ts", index)
}

// delSegment 记录被删的序号。
func (s *fakeSink) delSegment(index uint64) { s.deleted = append(s.deleted, index) }

// writeSegment 累计写入的字节数。
func (s *fakeSink) writeSegment(data []byte) { s.bytes += len(data) }

// writeIndex 保存最近一份索引文本。
func (s *fakeSink) writeIndex(text string, delay bool) {
	s.writes++
	if delay {
		s.delay = text
		return
	}
	s.index = text
}

// flushSegment 记录每个切片关闭时的时长。
func (s *fakeSink) flushSegment(durationMs uint64, _ string) {
	s.flushed = append(s.flushed, durationMs)
}

// newTestMaker 创建带假输出端的切片器，墙上时间固定。
func newTestMaker(opt makerOptions) (*maker, *fakeSink) {
	sink := &fakeSink{}
	wall := time.Date(2026, 12, 18, 23, 28, 6, 31_000_000, time.UTC)
	return newMaker(opt, sink, func() time.Time { return wall }), sink
}

// defaultOpt 是 config.ini 默认值对应的切片参数。
func defaultOpt() makerOptions {
	return makerOptions{segDuration: 2, segNumber: 3, segRetain: 5}
}

// feed 以 stepMs 的间隔喂 n 批数据，每 gop 批一个关键位置；start 是第一批的时间戳。
func feed(m *maker, start uint64, n, gop int, stepMs uint64) {
	for i := range n {
		m.inputData([]byte{0x47}, start+uint64(i)*stepMs, i%gop == 0)
	}
}

// TestMaker_CutsAfterDuration 关键位置只有在当前切片够长之后才切；第一个切片一遇到关键位置就开。
func TestMaker_CutsAfterDuration(t *testing.T) {
	m, sink := newTestMaker(defaultOpt())
	feed(m, 0, 100, 10, 100) // 每 100 毫秒一批，每秒一个关键位置，共 10 秒
	want := []uint64{0, 1, 2, 3, 4}
	if !slices.Equal(sink.opened, want) {
		t.Fatalf("开了切片 %v，期望 %v", sink.opened, want)
	}
	// 切片 0 从 0 开始，关键位置在 2000 时够长（2000 不小于 2000），所以上一个切片收尾时最后一批数据是 1900。
	if len(sink.flushed) == 0 || sink.flushed[0] != 1900 {
		t.Fatalf("第一个切片时长 %v，期望 1900", sink.flushed)
	}
}

// TestMaker_DataBeforeFirstKeyIsDropped 第一个关键位置之前的数据不写。
func TestMaker_DataBeforeFirstKeyIsDropped(t *testing.T) {
	m, sink := newTestMaker(defaultOpt())
	m.inputData([]byte{1}, 0, false)
	m.inputData([]byte{1}, 40, false)
	if sink.bytes != 0 || len(sink.opened) != 0 {
		t.Fatalf("没有切片时不该写数据：bytes=%d opened=%v", sink.bytes, sink.opened)
	}
	m.inputData([]byte{1}, 80, true)
	if sink.bytes != 1 || !slices.Equal(sink.opened, []uint64{0}) {
		t.Fatalf("关键位置到来后开始写：bytes=%d opened=%v", sink.bytes, sink.opened)
	}
}

// TestMaker_FirstSegmentDuration 第一个切片的起点取第一个关键位置的时间戳；之后的切片起点取上一批数据的时间戳。
func TestMaker_FirstSegmentDuration(t *testing.T) {
	m, sink := newTestMaker(defaultOpt())
	m.inputData([]byte{1}, 1000, true)
	m.inputData([]byte{1}, 1500, false)
	m.inputData([]byte{1}, 3100, true) // 3100-1000 够 2 秒，切
	m.inputData([]byte{1}, 3500, false)
	m.flushLastSegment(true)
	// 第一个切片：起点 1000，最后一批 1500，时长 500；第二个：起点 1500（上一批），最后一批 3500，时长 2000。
	if want := []uint64{500, 2000}; !slices.Equal(sink.flushed, want) {
		t.Fatalf("切片时长 %v，期望 %v", sink.flushed, want)
	}
}

// TestMaker_ZeroDurationFallback 切片里只有一批数据时时长算出来是 0，按 100 毫秒记。
func TestMaker_ZeroDurationFallback(t *testing.T) {
	m, sink := newTestMaker(defaultOpt())
	m.inputData([]byte{1}, 500, true)
	m.flushLastSegment(false)
	if !slices.Equal(sink.flushed, []uint64{100}) {
		t.Fatalf("时长 %v，期望 [100]", sink.flushed)
	}
	if !strings.Contains(sink.index, "#EXTINF:0.1,\nseg_0.ts\n") {
		t.Fatalf("索引里应是 0.1 秒：\n%s", sink.index)
	}
}

// TestMaker_IndexText 索引文本的逐行格式：头、TARGETDURATION 向上取整、MEDIA-SEQUENCE、EXTINF 三位有效数字。
func TestMaker_IndexText(t *testing.T) {
	m, sink := newTestMaker(defaultOpt())
	m.inputData([]byte{1}, 0, true)
	m.inputData([]byte{1}, 2867, false)
	m.inputData([]byte{1}, 2934, true)
	want := "#EXTM3U\n#EXT-X-VERSION:4\n#EXT-X-ALLOW-CACHE:NO\n#EXT-X-TARGETDURATION:3\n#EXT-X-MEDIA-SEQUENCE:0\n#EXTINF:2.87,\nseg_0.ts\n"
	if sink.index != want {
		t.Fatalf("索引：\n%q\n期望：\n%q", sink.index, want)
	}
	m.flushLastSegment(true)
	if !strings.HasSuffix(sink.index, "#EXT-X-ENDLIST\n") {
		t.Fatalf("eof 时索引末尾应有 ENDLIST：\n%s", sink.index)
	}
}

// TestMaker_Window 直播时 m3u8 只列最近 segNum 个切片，序号随之推进；磁盘上多留 segRetain 个，不到 segNum+segRetain 个时不删。
func TestMaker_Window(t *testing.T) {
	m, sink := newTestMaker(defaultOpt())
	feed(m, 0, 150, 10, 100) // 15 秒：每 2 秒一个切片，共 8 个（序号 0 到 7）
	m.flushLastSegment(false)
	if !strings.Contains(sink.index, "#EXT-X-MEDIA-SEQUENCE:5\n") {
		t.Fatalf("窗口序号不对：\n%s", sink.index)
	}
	if got := strings.Count(sink.index, "#EXTINF:"); got != 3 {
		t.Fatalf("窗口里应有 3 个切片，实际 %d：\n%s", got, sink.index)
	}
	if len(sink.deleted) != 0 {
		t.Fatalf("只有 8 个切片，没超过 3+5，不该删：%v", sink.deleted)
	}
}

// TestMaker_DeletesOldest 切片总数超过 segNum+segRetain 之后，每多一个就删掉最老的一个。
func TestMaker_DeletesOldest(t *testing.T) {
	m, sink := newTestMaker(defaultOpt())
	feed(m, 0, 300, 10, 100) // 30 秒：约 15 个切片
	if len(sink.deleted) == 0 {
		t.Fatal("应该删过切片")
	}
	for i, idx := range sink.deleted {
		if idx != uint64(i) {
			t.Fatalf("删除顺序 %v，应从 0 开始逐个递增", sink.deleted)
		}
	}
}

// TestMaker_VOD segNum 为 0 是点播：索引写 EVENT 类型、序号恒为 0、列出全部切片、什么也不删。
func TestMaker_VOD(t *testing.T) {
	opt := defaultOpt()
	opt.segNumber = 0
	m, sink := newTestMaker(opt)
	feed(m, 0, 200, 10, 100)
	m.flushLastSegment(false)
	if !strings.Contains(sink.index, "#EXT-X-PLAYLIST-TYPE:EVENT\n") || strings.Contains(sink.index, "ALLOW-CACHE") {
		t.Fatalf("点播应写 EVENT 类型：\n%s", sink.index)
	}
	if !strings.Contains(sink.index, "#EXT-X-MEDIA-SEQUENCE:0\n") {
		t.Fatalf("点播序号应为 0：\n%s", sink.index)
	}
	if got := strings.Count(sink.index, "#EXTINF:"); got != len(sink.opened) {
		t.Fatalf("点播应列出全部 %d 个切片，实际 %d", len(sink.opened), got)
	}
	if len(sink.deleted) != 0 {
		t.Fatalf("点播不该删切片：%v", sink.deleted)
	}
}

// TestMaker_Keep segKeep 一直保留：索引里的窗口照常只列最近 segNum 个，但磁盘上的切片一个也不删。
func TestMaker_Keep(t *testing.T) {
	opt := defaultOpt()
	opt.segKeep = true
	m, sink := newTestMaker(opt)
	feed(m, 0, 300, 10, 100)
	if len(sink.deleted) != 0 {
		t.Fatalf("segKeep 不该删切片：%v", sink.deleted)
	}
	if got := strings.Count(sink.index, "#EXTINF:"); got != 3 {
		t.Fatalf("segKeep 时索引窗口仍是 3 个切片，实际 %d", got)
	}
}

// TestMaker_Delay segDelay 大于 0 时额外写延迟索引，窗口多包含 segDelay 个切片，序号相应靠前。
func TestMaker_Delay(t *testing.T) {
	opt := defaultOpt()
	opt.segDelay = 2
	m, sink := newTestMaker(opt)
	feed(m, 0, 150, 10, 100)
	m.flushLastSegment(false)
	if sink.delay == "" {
		t.Fatal("应该写过延迟索引")
	}
	if got := strings.Count(sink.delay, "#EXTINF:"); got != 5 {
		t.Fatalf("延迟索引应有 3+2 个切片，实际 %d", got)
	}
	if got := strings.Count(sink.index, "#EXTINF:"); got != 3 {
		t.Fatalf("普通索引仍然是 3 个切片，实际 %d", got)
	}
	var seqNormal, seqDelay int
	if _, err := fmt.Sscanf(sink.index[strings.Index(sink.index, "MEDIA-SEQUENCE:"):], "MEDIA-SEQUENCE:%d", &seqNormal); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Sscanf(sink.delay[strings.Index(sink.delay, "MEDIA-SEQUENCE:"):], "MEDIA-SEQUENCE:%d", &seqDelay); err != nil {
		t.Fatal(err)
	}
	if seqNormal-seqDelay != 2 {
		t.Fatalf("延迟索引的序号应比普通索引小 2：%d 和 %d", seqDelay, seqNormal)
	}
}

// TestMaker_FastRegister 开了 fastRegister，第二个切片也是一遇到关键位置就切，不管够不够长；没开时要等够长。
func TestMaker_FastRegister(t *testing.T) {
	for _, fast := range []bool{false, true} {
		opt := defaultOpt()
		opt.fastRegister = fast
		m, sink := newTestMaker(opt)
		m.inputData([]byte{1}, 0, true)
		m.inputData([]byte{1}, 500, true)
		want := 1
		if fast {
			want = 2
		}
		if len(sink.opened) != want {
			t.Fatalf("fastRegister=%v 开了 %d 个切片，期望 %d", fast, len(sink.opened), want)
		}
		m.inputData([]byte{1}, 1000, true) // 第三个：两种设置下都要等够长，不切
		if len(sink.opened) != want {
			t.Fatalf("fastRegister=%v 第三个切片不该立即切：%v", fast, sink.opened)
		}
	}
}

// TestMaker_TimestampRegression 时间戳回退时切片时长重新计时：这一批数据当作新切片的起点，不会被当成负时长。
func TestMaker_TimestampRegression(t *testing.T) {
	m, sink := newTestMaker(defaultOpt())
	m.inputData([]byte{1}, 10_000, true)
	m.inputData([]byte{1}, 10_500, false)
	m.inputData([]byte{1}, 100, false) // 回退
	m.inputData([]byte{1}, 900, false)
	m.flushLastSegment(false)
	if !slices.Equal(sink.flushed, []uint64{800}) {
		t.Fatalf("回退后切片时长 %v，期望 [800]", sink.flushed)
	}
}

// TestMaker_ResetFlushesSegment data 为空（轨道重置）时当前切片收尾，之后的数据要等下一个关键位置才写。
func TestMaker_ResetFlushesSegment(t *testing.T) {
	m, sink := newTestMaker(defaultOpt())
	m.inputData([]byte{1}, 0, true)
	m.inputData([]byte{1}, 500, false)
	m.inputData(nil, 500, false)
	if len(sink.flushed) != 1 || m.lastFileName != "" {
		t.Fatalf("重置时应收尾当前切片：flushed=%v name=%q", sink.flushed, m.lastFileName)
	}
	before := sink.bytes
	m.inputData([]byte{1}, 600, false)
	if sink.bytes != before {
		t.Fatal("没有打开的切片时不该写数据")
	}
	if strings.Contains(sink.index, "ENDLIST") {
		t.Fatal("重置不是结束，索引里不该有 ENDLIST")
	}
}

// TestMaker_ProgramDateTime 开了 programDateTime，每个切片前写一行 UTC 开始时间（毫秒、带 Z）。
func TestMaker_ProgramDateTime(t *testing.T) {
	opt := defaultOpt()
	opt.programDateTime = true
	m, sink := newTestMaker(opt)
	m.inputData([]byte{1}, 0, true)
	m.inputData([]byte{1}, 500, false)
	m.flushLastSegment(false)
	if !strings.Contains(sink.index, "#EXT-X-PROGRAM-DATE-TIME:2026-12-18T23:28:06.031Z\n#EXTINF:0.5,\nseg_0.ts\n") {
		t.Fatalf("缺少 PROGRAM-DATE-TIME：\n%s", sink.index)
	}
}

// TestMaker_Reset 清空后回到初始状态：序号从 0 重新开始。
func TestMaker_Reset(t *testing.T) {
	m, sink := newTestMaker(defaultOpt())
	feed(m, 0, 50, 10, 100)
	m.reset()
	m.inputData([]byte{1}, 9000, true)
	if got := sink.opened[len(sink.opened)-1]; got != 0 {
		t.Fatalf("清空后新切片序号应为 0，实际 %d", got)
	}
}

// TestMaker_TargetDuration 取窗口里最长切片向上取整。
func TestMaker_TargetDuration(t *testing.T) {
	cases := map[int]int{0: 0, 1: 1, 999: 1, 1000: 1, 1001: 2, 2000: 2, 2867: 3, 10_001: 11}
	for ms, want := range cases {
		if got := targetDuration([]segment{{durationMs: ms}}); got != want {
			t.Errorf("targetDuration(%d) = %d，期望 %d", ms, got, want)
		}
	}
}

// TestFormatExtinf EXTINF 用 C++ setprecision(3) 的规则：三位有效数字，去尾零，大数用指数。
func TestFormatExtinf(t *testing.T) {
	cases := map[int]string{
		100: "0.1", 500: "0.5", 1000: "1", 1234: "1.23", 2000: "2", 2870: "2.87", 2867: "2.87",
		12_345: "12.3", 100_000: "100", 123_456: "123", 1_000_000: "1e+03", 1: "0.001", 10: "0.01",
	}
	for ms, want := range cases {
		if got := formatExtinf(ms); got != want {
			t.Errorf("formatExtinf(%d) = %q，期望 %q", ms, got, want)
		}
	}
}

// TestMaker_MatchesOracleSample 用官方版实际切出的两个切片里的时间戳（毫秒）和关键帧标记驱动切片器，
// 索引里两个切片的时长要和官方版一致：2.87 和 2。夹具同 TestTSMuxMatchesOracle。
func TestMaker_MatchesOracleSample(t *testing.T) {
	data := append(readTS(t, "oracle_h264_seg0.ts"), readTS(t, "oracle_h264_seg1.ts")...)
	m, sink := newTestMaker(defaultOpt())
	for _, u := range parseTS(t, data) {
		m.inputData(u.payload[:1], uint64(u.dts/90), u.idr)
	}
	m.flushLastSegment(false)
	if len(sink.opened) != 2 {
		t.Fatalf("应该切出 2 个切片，实际 %v", sink.opened)
	}
	want := "#EXTM3U\n#EXT-X-VERSION:4\n#EXT-X-ALLOW-CACHE:NO\n#EXT-X-TARGETDURATION:3\n#EXT-X-MEDIA-SEQUENCE:0\n#EXTINF:2.87,\nseg_0.ts\n#EXTINF:2,\nseg_1.ts\n"
	if sink.index != want {
		t.Fatalf("索引：\n%s\n期望：\n%s", sink.index, want)
	}
}

// TestMaker_FMP4Index 测试 isFMP4 为 true 时生成 VERSION:7 与 EXT-X-MAP 标签。
func TestMaker_FMP4Index(t *testing.T) {
	opt := defaultOpt()
	opt.isFMP4 = true
	m, sink := newTestMaker(opt)
	m.inputData([]byte("frame"), 0, true)
	m.inputData([]byte("frame2"), 2000, true)
	m.flushLastSegment(false)

	if !strings.Contains(sink.index, "#EXT-X-VERSION:7") {
		t.Fatalf("fMP4 期望版本为 7，实际得到: %s", sink.index)
	}
	if !strings.Contains(sink.index, `#EXT-X-MAP:URI="init.mp4"`) {
		t.Fatalf("fMP4 期望包含 EXT-X-MAP，实际得到: %s", sink.index)
	}
}
