package hlsplayer

import (
	"cmp"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// 允许的时长上限按 time.Duration 的最大值和超时倍数确定，以免换算时溢出。
const maxSegmentSeconds = math.MaxInt64 / 1e9 / maxTimeoutMultiple

// Segment 是一个 TS 或子播放列表条目。
type Segment struct {
	URL      string  // 绝对地址
	Duration float64 // #EXTINF 时长（秒）
	// 子 m3u8 时用于选最高带宽
	Bandwidth     int
	Discontinuity bool
}

// Playlist 是解析后的 m3u8 索引。
type Playlist struct {
	IsM3U8        bool
	Live          bool
	TargetDur     int
	Sequence      int64
	TotalDuration float64
	Inner         bool      // 主列表（多码率）
	Segments      []Segment // 媒体列表的切片（按出现顺序）
	Variants      []Segment // 主列表里的子 m3u8（按带宽升序，播放时取最后一个）
	Discontinuity bool      // 最近一次解析是否见到 #EXT-X-DISCONTINUITY
	MapURI        string    // #EXT-X-MAP URI，相对 base 解析后
}

// ParseM3U8 解析 m3u8 文本，base 用于把相对 URL 合成绝对地址（与官方 Parser::mergeUrl 一致）。
// 允许超长：需要集中逐行遍历并解析 HLS 各种标签头部、切片与多码率变体。
func ParseM3U8(base, raw string) (*Playlist, error) {
	p := &Playlist{Live: true}
	if strings.TrimSpace(raw) == "" {
		return p, errNotM3U8
	}
	var extinf float64
	var pendingVariant Segment
	var innerNext, reset bool
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if len(line) < 2 {
			continue
		}
		if line[0] != '#' {
			if extinf > 0 || innerNext {
				seg := Segment{URL: resolveURL(base, line), Duration: extinf}
				if innerNext {
					seg.Bandwidth = pendingVariant.Bandwidth
					p.Variants = append(p.Variants, seg)
					innerNext = false
					p.Inner = true
				} else {
					seg.Discontinuity = reset
					reset = false
					p.Segments = append(p.Segments, seg)
				}
				extinf = 0
				continue
			}
			continue
		}
		switch {
		case line == "#EXTM3U":
			p.IsM3U8 = true
		case strings.HasPrefix(line, "#EXTINF:"):
			if _, dur, ok := strings.Cut(line, ":"); ok {
				part, _, _ := strings.Cut(dur, ",")
				var err error
				extinf, err = strconv.ParseFloat(strings.TrimSpace(part), 64)
				if err != nil || extinf <= 0 || math.IsNaN(extinf) || extinf >= maxSegmentSeconds {
					return p, errNotM3U8
				}
				p.TotalDuration += extinf
			}
		case strings.HasPrefix(line, "#EXT-X-TARGETDURATION:"):
			n, ok := atoiSuffix(line, "#EXT-X-TARGETDURATION:")
			if !ok || n < 0 || float64(n) >= maxSegmentSeconds {
				return p, errNotM3U8
			}
			p.TargetDur = n
		case strings.HasPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"):
			n, ok := parseInt64Suffix(line, "#EXT-X-MEDIA-SEQUENCE:")
			if !ok || n < 0 {
				return p, errNotM3U8
			}
			p.Sequence = n
		case strings.HasPrefix(line, "#EXT-X-ENDLIST"):
			p.Live = false
		case strings.HasPrefix(line, "#EXT-X-DISCONTINUITY"):
			p.Discontinuity = true
			reset = true
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			if u := parseAttrURI(line); u != "" {
				p.MapURI = resolveURL(base, u)
			}
		case strings.HasPrefix(line, "#EXT-X-STREAM-INF:"):
			innerNext = true
			pendingVariant.Bandwidth = parseBandwidth(line)
		}
	}
	if !p.IsM3U8 {
		return p, errNotM3U8
	}
	slices.SortStableFunc(p.Variants, func(a, b Segment) int { return cmp.Compare(a.Bandwidth, b.Bandwidth) })
	return p, nil
}

// resolveURL 把相对路径合成绝对 URL。
func resolveURL(base, ref string) string {
	b, err := url.Parse(base)
	if err != nil {
		return ref
	}
	r, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return b.ResolveReference(r).String()
}

// atoiSuffix 从形如「前缀+数字」的行里取出整数。
func atoiSuffix(line, prefix string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, prefix)))
	return n, err == nil
}

// parseInt64Suffix 从形如「前缀+数字」的行里取出 int64。
func parseInt64Suffix(line, prefix string) (int64, bool) {
	n, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, prefix)), 10, 64)
	return n, err == nil
}

// parseBandwidth 从 EXT-X-STREAM-INF 行读出 BANDWIDTH。
func parseBandwidth(line string) int {
	const key = "BANDWIDTH="
	if i := strings.Index(line, key); i < 0 {
		return 0
	} else {
		rest := line[i+len(key):]
		if j := strings.IndexAny(rest, ",\r\n"); j >= 0 {
			rest = rest[:j]
		}
		n, err := strconv.Atoi(strings.TrimSpace(rest))
		if err != nil {
			return 0
		}
		return n
	}
}

// parseAttrURI 从 EXT-X-MAP 等标签里取出 URI="..." 的值。
func parseAttrURI(line string) string {
	const key = `URI="`
	i := strings.Index(line, key)
	if i < 0 {
		return ""
	}
	rest := line[i+len(key):]
	if j := strings.Index(rest, `"`); j >= 0 {
		return rest[:j]
	}
	return ""
}
