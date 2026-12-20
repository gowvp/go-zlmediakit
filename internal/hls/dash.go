package hls

import (
	"fmt"
	"strings"
	"time"
)

const (
	// DASH 时间轴与 HLS 使用同一毫秒时间戳，片内最多每半秒刷新一次内存清单。
	dashScale     = 1000
	dashRefreshMs = 500
	// 直播时间原点每次至少能校正 50 毫秒，大于三片的跳变直接同步。
	dashMinStepMs    = 50
	dashJumpSegments = 3
	// 官方直播播放器的刷新间隔为一到两秒，展示延迟尽量留出四秒。
	dashMinUpdateMs      = 1000
	dashMaxUpdateMs      = 2000
	dashPreferredDelayMs = 4000
	// 建议缓冲量先取两秒或最长片长，再按剩余空间缩短，最低一秒。
	dashBufferMs    = 2000
	dashMinBufferMs = 1000
	// 滑窗深度多留半片，最多两秒。
	dashMarginMs = 2000
)

// dashClock 记录同一条流从媒体时间到 UTC 时间的映射，由录制器持锁维护。
type dashClock struct {
	start     int64
	published int64
}

// advance 让直播边缘跟随分片进度，正常时每次最多校正刷新间隔的四分之一，防止播放时钟突跳。
func (c *dashClock) advance(now, end, longest int64) {
	target := max(now-end, 0)
	delta := target - c.start
	limit := dashJumpSegments * longest
	if c.start == 0 || c.published == 0 || now <= c.published || delta > limit || delta < -limit {
		c.start = target
	} else {
		step := max((now-c.published)/4, dashMinStepMs)
		c.start += min(max(delta, -step), step)
	}
	c.published = now
}

// dashWindow 汇总当前可见窗口的属性。延迟索引独有的旧片不参与码率和播放延迟计算。
type dashWindow struct {
	duration, longest, bandwidth int64
	delay, update, buffer, depth int64
}

// measureDASH 线性扫描一次窗口，按实际片长限制缓冲，避免播放器要求的缓冲大于可拉取区间。
func measureDASH(list []segment) dashWindow {
	var w dashWindow
	var size int64
	for _, s := range list {
		w.duration += int64(s.durationMs)
		w.longest = max(w.longest, int64(s.durationMs))
		size += s.size
	}
	w.bandwidth = size * 8 * dashScale / w.duration
	limit := w.duration - w.longest
	if limit == 0 {
		limit = w.duration / 2
	}
	w.delay = min(max(w.longest*2, dashPreferredDelayMs), limit)
	w.update = min(max(w.longest/3, dashMinUpdateMs), dashMaxUpdateMs)
	w.depth = w.duration + min(w.longest/2, dashMarginMs)
	w.buffer = min(max(w.longest, dashBufferMs), max(w.delay-w.longest-w.update, dashMinBufferMs))
	return w
}

// publishDASH 用普通 m3u8 的窗口生成清单。片内刷新只使用已封口的片，不能提前暴露正在写入的文件。
func (m *maker) publishDASH(eof, memoryOnly bool) {
	if len(m.segments) == 0 || m.opt.writeDASH == nil {
		return
	}
	now := m.now().UnixMilli()
	if memoryOnly && (!m.isLive() || now-m.dash.published < dashRefreshMs) {
		return
	}
	list := m.segments
	if n := int(m.opt.segNumber); n > 0 && n < len(list) {
		list = list[len(list)-n:]
	}
	w := measureDASH(list)
	m.dash.advance(now, m.totalMs, w.longest)
	var sb strings.Builder
	sb.WriteString("<?xml version=\"1.0\" encoding=\"utf-8\"?>\n")
	sb.WriteString(`<MPD xmlns="urn:mpeg:dash:schema:mpd:2011" profiles="urn:mpeg:dash:profile:isoff-live:2011"`)
	m.dash.header(&sb, w, m.isLive() && !eof)
	mime := "audio/mp4"
	if m.opt.haveVideo {
		mime = "video/mp4"
	}
	sb.WriteString("  <Period id=\"1\" start=\"PT0S\">\n")
	fmt.Fprintf(&sb, "    <AdaptationSet id=\"1\" mimeType=\"%s\" segmentAlignment=\"true\" startWithSAP=\"1\">\n", mime)
	fmt.Fprintf(&sb, `      <Representation id="r1" bandwidth="%d"`, w.bandwidth)
	if m.opt.codecs != "" {
		fmt.Fprintf(&sb, ` codecs="%s"`, m.opt.codecs)
	}
	sb.WriteString(">\n")
	writeDASHList(&sb, list)
	sb.WriteString("      </Representation>\n    </AdaptationSet>\n  </Period>\n</MPD>\n")
	m.opt.writeDASH(sb.String(), memoryOnly)
}

// header 写出动态或静态清单头。直播的发布时间与校时值来自同一次时钟采样。
func (c dashClock) header(sb *strings.Builder, w dashWindow, live bool) {
	now := time.UnixMilli(c.published).UTC().Format(programDateTimeLayout)
	if live {
		start := time.UnixMilli(c.start).UTC().Format(programDateTimeLayout)
		fmt.Fprintf(sb, ` type="dynamic" availabilityStartTime="%s" publishTime="%s"`, start, now)
		fmt.Fprintf(sb, ` timeShiftBufferDepth="%s" suggestedPresentationDelay="%s" minimumUpdatePeriod="%s"`, dashDuration(w.depth), dashDuration(w.delay), dashDuration(w.update))
	} else {
		fmt.Fprintf(sb, ` type="static" mediaPresentationDuration="%s"`, dashDuration(w.duration))
	}
	fmt.Fprintf(sb, " minBufferTime=\"%s\">\n", dashDuration(w.buffer))
	if live {
		fmt.Fprintf(sb, "  <UTCTiming schemeIdUri=\"urn:mpeg:dash:utc:direct:2014\" value=\"%s\"/>\n", now)
	}
}

// dashDuration 把毫秒转换成清单要求的秒数，始终保留三位小数。
func dashDuration(ms int64) string {
	return fmt.Sprintf("PT%d.%03dS", ms/dashScale, ms%dashScale)
}

// writeDASHList 按相同顺序线性写出时间轴和地址，对 URL 参数使用官方的 XML 实体拼写。
func writeDASHList(sb *strings.Builder, list []segment) {
	fmt.Fprintf(sb, "        <SegmentList timescale=\"%d\">\n", dashScale)
	sb.WriteString("          <Initialization sourceURL=\"init.mp4\"/>\n          <SegmentTimeline>\n")
	for _, s := range list {
		fmt.Fprintf(sb, "            <S t=\"%d\" d=\"%d\"/>\n", s.startMs, s.durationMs)
	}
	sb.WriteString("          </SegmentTimeline>\n")
	escape := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;", "'", "&apos;")
	for _, s := range list {
		fmt.Fprintf(sb, "          <SegmentURL media=\"%s\"/>\n", escape.Replace(s.name))
	}
	sb.WriteString("        </SegmentList>\n")
}
