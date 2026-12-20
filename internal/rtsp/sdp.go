package rtsp

import (
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// 解析 SDP 用到的固定值。
const (
	// unsetPT 是 SDP 段还没有确定负载类型时的初值（标题段永远是这个值），
	// 此时 rtpmap、fmtp 不做负载类型匹配。
	unsetPT = 0xff
	// sdpTokenMax 是 m= 行里类型、协议和 rtpmap 里编码名最多读取的字符数（官方缓冲区 16 字节）。
	sdpTokenMax = 15
	// sdpTrimChars 是行首尾要去掉的字符，和官方 trim 的默认值一致。
	sdpTrimChars = " \r\n\t"
)

// sdpAttr 是一条 a= 属性。同名属性允许重复，按出现顺序保存。
type sdpAttr struct {
	key, value string
}

// SDPTrack 是 SDP 里的一个段：第一个是 m= 之前的标题段，后面每个 m= 行一段。
type SDPTrack struct {
	// Type 是段类型，标题段是 TrackTitle，类型字符串不认识时是 TrackInvalid。
	Type media.TrackType
	// PT 是 m= 行的负载类型，rtpmap 只有三个字段时会被 rtpmap 里的值覆盖。
	PT int
	// Port 是 m= 行的端口，只保存不校验（官方版也不校验）。
	Port int
	// Codec 是 rtpmap 里的编码名，没有 rtpmap 时为空。
	Codec string
	// SampleRate 是采样率或时钟频率，初值来自静态负载类型表。
	SampleRate int
	// Channels 是声道数，初值来自静态负载类型表。
	Channels int
	// Control 是第一条 a=control 的值。
	Control string
	// Fmtp 是 a=fmtp 里第一个空格之后的部分。
	Fmtp string
	// Bandwidth 是 b= 行的内容。
	Bandwidth string

	sourceIndex int // 只用于本地转协议，在线路上的 RTP 通道编号仍按类型分配。
	attrs       []sdpAttr
}

// SDP 是解析后的会话描述。
type SDP struct {
	// Tracks 的第 0 项是标题段，其余是各个 m= 段，顺序和文本一致。
	Tracks []*SDPTrack
}

// ParseSDP 解析 SDP 文本。它不会失败：认不出的行直接忽略，和官方版一样，
// 是否可用交给 Available 判断。
func ParseSDP(text string) *SDP {
	title := &SDPTrack{Type: media.TrackTitle, PT: unsetPT}
	s := &SDP{Tracks: []*SDPTrack{title}}
	cur := title
	for _, line := range splitLines(text) {
		line = strings.Trim(line, sdpTrimChars)
		if len(line) < 2 || line[1] != '=' {
			continue
		}
		cur = s.applyLine(cur, line[0], line[2:])
	}
	for _, t := range s.Tracks {
		t.resolve()
	}
	return s
}

// splitLines 按 \n 切行并丢掉空行，和官方 split 一致（\r 由后面的 trim 去掉）。
func splitLines(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return r == '\n' })
}

// applyLine 处理一行 "x=value"，返回之后的行应当归属的段。
func (s *SDP) applyLine(cur *SDPTrack, opt byte, val string) *SDPTrack {
	switch opt {
	case 'b':
		cur.Bandwidth = val
	case 'm':
		// m= 行解析失败时新段不入列表，但后面的 a= 行仍然写进这个废弃段，不会混进上一段。
		t := &SDPTrack{PT: unsetPT}
		if t.parseMediaLine(val) {
			s.Tracks = append(s.Tracks, t)
		}
		return t
	case 'a':
		cur.addAttr(val)
	}
	return cur
}

// parseMediaLine 解析 m= 行，成功返回 true。支持 "类型 端口 协议 负载类型" 和
// "类型 端口/个数 协议 负载类型" 两种写法，只读第一个负载类型。
func (t *SDPTrack) parseMediaLine(val string) bool {
	typ, port, pt, ok := scanMediaLine(val)
	if !ok {
		return false
	}
	t.PT = pt
	t.Port = port
	t.SampleRate = staticPayloads[pt].clockRate
	t.Channels = staticChannels(pt)
	t.Type = media.TrackTypeByName(typ)
	return true
}

// scanMediaLine 先按四字段写法扫描，失败再按带端口个数的五字段写法扫描。
func scanMediaLine(val string) (typ string, port, pt int, ok bool) {
	c := newScanner(val)
	c.skipSpace()
	if typ, ok = c.scanUntil(sdpTokenMax, " "); ok {
		c.skipSpace()
		if port, ok = c.scanInt(); ok {
			c.skipSpace()
			if _, ok = c.scanUntil(sdpTokenMax, " "); ok {
				c.skipSpace()
				if pt, ok = c.scanInt(); ok {
					return typ, port, pt, true
				}
			}
		}
	}
	return scanMediaLine5(val)
}

// scanMediaLine5 扫描 "类型 端口/个数 协议 负载类型"。
func scanMediaLine5(val string) (typ string, port, pt int, ok bool) {
	c := newScanner(val)
	c.skipSpace()
	if typ, ok = c.scanUntil(sdpTokenMax, " "); !ok {
		return "", 0, 0, false
	}
	c.skipSpace()
	if port, ok = c.scanInt(); !ok || !c.lit('/') {
		return "", 0, 0, false
	}
	if _, ok = c.scanInt(); !ok {
		return "", 0, 0, false
	}
	c.skipSpace()
	if _, ok = c.scanUntil(sdpTokenMax, " "); !ok {
		return "", 0, 0, false
	}
	c.skipSpace()
	if pt, ok = c.scanInt(); !ok {
		return "", 0, 0, false
	}
	return typ, port, pt, true
}

// addAttr 保存一条 a= 属性："key:value" 拆成键值，没有冒号（或冒号在开头）时整行当键、值为空。
// 官方用 C 字符串查找冒号，所以先按 NUL 截断。
func (t *SDPTrack) addAttr(val string) {
	cv := cstr(val)
	if i := strings.IndexByte(cv, ':'); i > 0 {
		t.attrs = append(t.attrs, sdpAttr{key: cv[:i], value: cv[i+1:]})
		return
	}
	t.attrs = append(t.attrs, sdpAttr{key: val})
}

// attrValues 按出现顺序返回某个键（区分大小写）的全部值。
func (t *SDPTrack) attrValues(key string) []string {
	var out []string
	for _, a := range t.attrs {
		if a.key == key {
			out = append(out, a.value)
		}
	}
	return out
}

// resolve 在整份 SDP 读完后，依次处理 rtpmap、fmtp、control，并补上视频默认时钟频率。
func (t *SDPTrack) resolve() {
	t.applyRtpmaps()
	t.applyFmtps()
	if v := t.attrValues("control"); len(v) > 0 {
		t.Control = v[0]
	}
	if t.SampleRate == 0 && t.Type == media.TrackVideo {
		t.SampleRate = videoClockRate
	}
}

// ptMatches 判断属性开头的负载类型是否属于本段。读不出数字时官方读到的是未初始化的值，
// 结果不确定，这里按不匹配处理。
func (t *SDPTrack) ptMatches(value string) (int, bool) {
	pt, ok := newScanner(value).scanInt()
	if !ok {
		return 0, t.PT == unsetPT
	}
	return pt, t.PT == pt || t.PT == unsetPT
}

// applyRtpmaps 逐条处理 rtpmap：负载类型不属于本段的忽略；四字段写法设置编码名、采样率、声道，
// 三字段写法设置编码名、采样率并把本段负载类型改成 rtpmap 里的值。多条匹配时后面的覆盖前面的。
func (t *SDPTrack) applyRtpmaps() {
	for _, v := range t.attrValues("rtpmap") {
		if _, ok := t.ptMatches(v); !ok {
			continue
		}
		if codec, rate, ch, ok := scanRtpmap4(v); ok {
			t.Codec, t.SampleRate, t.Channels = codec, rate, ch
		} else if pt, codec, rate, ok := scanRtpmap3(v); ok {
			t.PT, t.Codec, t.SampleRate = pt, codec, rate
		}
	}
}

// scanRtpmap4 扫描 "pt 编码名/采样率/声道"。
func scanRtpmap4(v string) (codec string, rate, ch int, ok bool) {
	c := newScanner(v)
	if _, ok = c.scanInt(); !ok {
		return
	}
	c.skipSpace()
	if codec, ok = c.scanUntil(sdpTokenMax, "/"); !ok || !c.lit('/') {
		return "", 0, 0, false
	}
	if rate, ok = c.scanInt(); !ok || !c.lit('/') {
		return "", 0, 0, false
	}
	if ch, ok = c.scanInt(); !ok {
		return "", 0, 0, false
	}
	return codec, rate, ch, true
}

// scanRtpmap3 扫描 "pt 编码名/采样率"。
func scanRtpmap3(v string) (pt int, codec string, rate int, ok bool) {
	c := newScanner(v)
	if pt, ok = c.scanInt(); !ok {
		return
	}
	c.skipSpace()
	if codec, ok = c.scanUntil(sdpTokenMax, "/"); !ok || !c.lit('/') {
		return 0, "", 0, false
	}
	if rate, ok = c.scanInt(); !ok {
		return 0, "", 0, false
	}
	return pt, codec, rate, true
}

// applyFmtps 逐条处理 fmtp：负载类型匹配的取第一个空格之后的部分，多条时后面的覆盖前面的。
func (t *SDPTrack) applyFmtps() {
	for _, v := range t.attrValues("fmtp") {
		if _, ok := t.ptMatches(v); !ok {
			continue
		}
		cv := cstr(v)
		if i := strings.IndexByte(cv, ' '); i >= 0 {
			t.Fmtp = cv[i+1:]
		} else {
			t.Fmtp = ""
		}
	}
}

// Available 判断这份 SDP 有没有音频或视频段。没有时官方 ANNOUNCE 回 403。
func (s *SDP) Available() bool {
	for _, t := range s.Tracks {
		if t.Type == media.TrackAudio || t.Type == media.TrackVideo {
			return true
		}
	}
	return false
}

// AvailableTracks 返回可用的段：只取第一个音频段和第一个视频段，其余同类型的段被忽略，
// 顺序和它们在文本里出现的顺序一致。
func (s *SDP) AvailableTracks() []*SDPTrack {
	var out []*SDPTrack
	var audio, video bool
	for _, t := range s.Tracks {
		switch {
		case t.Type == media.TrackAudio && !audio:
			audio = true
			out = append(out, t)
		case t.Type == media.TrackVideo && !video:
			video = true
			out = append(out, t)
		}
	}
	return out
}
