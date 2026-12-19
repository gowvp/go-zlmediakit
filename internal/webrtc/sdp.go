package webrtc

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/pion/sdp/v3"
)

const (
	attrIceLite = "ice-lite"
)

// Negotiator 在 pion 生成的 SDP 之上做官方版同款调整：编码优先级、ice-lite、比特率 fmtp。
type Negotiator struct {
	Settings Settings
	// IceLite 是否在会话级与媒体级插入 a=ice-lite（官方 RtcTrackConfigure 默认 true）。
	IceLite bool
}

// NormalizeOffer 解析 offer SDP；解析失败返回错误，不 panic。
func NormalizeOffer(raw string) (*sdp.SessionDescription, error) {
	// pion/sdp 解析器按 CRLF 分帧，LF-only 会解析失败（与浏览器/官方 SDP 的 CRLF 习惯一致）。
	raw = strings.TrimSpace(raw)
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\n", "\r\n")
	if raw != "" && !strings.HasSuffix(raw, "\r\n") {
		raw += "\r\n"
	}
	var sd sdp.SessionDescription
	if err := sd.Unmarshal([]byte(raw)); err != nil {
		return nil, err
	}
	return &sd, nil
}

// ApplyAnswerAdjustments 对 answer/offer 描述做官方版协商层会做的属性与负载类型调整。
func (n Negotiator) ApplyAnswerAdjustments(sd *sdp.SessionDescription) {
	if sd == nil {
		return
	}
	hasIceLite := hasAttr(sd.Attributes, attrIceLite)
	if n.IceLite && !hasIceLite {
		ensureAttr(&sd.Attributes, attrIceLite, "")
	}
	for i := range sd.MediaDescriptions {
		md := sd.MediaDescriptions[i]
		if n.IceLite && !hasIceLite && !hasAttr(md.Attributes, attrIceLite) {
			ensureAttr(&md.Attributes, attrIceLite, "")
		}
		n.reorderMediaCodecs(md)
		n.applyBitrateFMTP(md)
	}
}

// hasAttr 检查属性列表中是否存在指定键名。
func hasAttr(attrs []sdp.Attribute, key string) bool {
	for _, a := range attrs {
		if strings.EqualFold(a.Key, key) {
			return true
		}
	}
	return false
}

// reorderMediaCodecs 按官方 matchMedia 语义在 answer 里只保留选中的主要编码及其关联的 rtx/red/ulpfec。
// 允许超长：需要集中按偏好协商编码、保留首个匹配 plan 并剥离未选中格式。
func (n Negotiator) reorderMediaCodecs(md *sdp.MediaDescription) {
	if md == nil {
		return
	}
	prefs := n.Settings.PreferredCodecV
	if strings.EqualFold(md.MediaName.Media, "audio") {
		prefs = n.Settings.PreferredCodecA
	}
	if len(prefs) == 0 {
		return
	}
	selectedPT, ok := pickPayloadType(md, prefs)
	if !ok {
		return
	}
	selectedStr := strconv.FormatInt(int64(selectedPT), 10)
	keepSet := map[string]bool{selectedStr: true}
	var keptFormats []string
	keptFormats = append(keptFormats, selectedStr)

	for _, a := range md.Attributes {
		if a.Key == "fmtp" {
			ptStr, rest, ok := strings.Cut(a.Value, " ")
			if ok && strings.Contains(rest, "apt="+selectedStr) {
				if !keepSet[ptStr] {
					keepSet[ptStr] = true
					keptFormats = append(keptFormats, ptStr)
				}
			}
		}
	}
	md.MediaName.Formats = keptFormats

	var newAttrs []sdp.Attribute
	for _, a := range md.Attributes {
		switch a.Key {
		case "rtpmap", "fmtp", "rtcp-fb":
			ptStr, _, _ := strings.Cut(a.Value, " ")
			if keepSet[ptStr] {
				newAttrs = append(newAttrs, a)
			}
		default:
			newAttrs = append(newAttrs, a)
		}
	}
	md.Attributes = newAttrs
}

// pickPayloadType 在媒体段里按偏好列表在 Formats 顺序中寻找第一个能对应的 rtpmap 负载类型。
func pickPayloadType(md *sdp.MediaDescription, preferred []string) (uint8, bool) {
	codecMap := mediaCodecs(md)
	for _, want := range preferred {
		want = strings.ToUpper(strings.TrimSpace(want))
		for _, ptStr := range md.MediaName.Formats {
			pt, err := strconv.ParseUint(ptStr, 10, 8)
			if err != nil {
				continue
			}
			if name, ok := codecMap[uint8(pt)]; ok && codecNameMatches(want, name) {
				return uint8(pt), true
			}
		}
	}
	return 0, false
}

// mediaCodecs 从 a=rtpmap 抽出「负载类型 → 编码名」表，编码名统一成大写。
func mediaCodecs(md *sdp.MediaDescription) map[uint8]string {
	out := make(map[uint8]string)
	for _, a := range md.Attributes {
		if a.Key != "rtpmap" {
			continue
		}
		ptStr, codecPart, ok := strings.Cut(a.Value, " ")
		if !ok {
			continue
		}
		pt, err := strconv.ParseUint(strings.TrimSpace(ptStr), 10, 8)
		if err != nil {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimSpace(codecPart), "/")
		out[uint8(pt)] = strings.ToUpper(name)
	}
	return out
}

// codecNameMatches 判断配置里的编码别名是否与 SDP 里的 rtpmap 名一致（含 HEVC/H265 等别名）。
func codecNameMatches(preferred, actual string) bool {
	actual = strings.ToUpper(actual)
	if preferred == actual {
		return true
	}
	switch preferred {
	case "MPEG4-GENERIC":
		return actual == "MPEG4-GENERIC" || actual == "MP4A-LATM"
	case "H264":
		return actual == "H264"
	case "H265":
		return actual == "H265" || actual == "HEVC"
	}
	return false
}

// applyBitrateFMTP 在视频 fmtp 上写入 x-google-*-bitrate，和官方 RtcConfigure 的比特率行一致。
func (n Negotiator) applyBitrateFMTP(md *sdp.MediaDescription) {
	if md == nil || !strings.EqualFold(md.MediaName.Media, "video") {
		return
	}
	if n.Settings.MaxBitrate == 0 && n.Settings.MinBitrate == 0 && n.Settings.StartBitrate == 0 {
		return
	}
	pt, ok := pickPayloadType(md, n.Settings.PreferredCodecV)
	if !ok && len(md.MediaName.Formats) > 0 {
		v, err := strconv.ParseUint(md.MediaName.Formats[0], 10, 8)
		if err == nil {
			pt = uint8(v)
			ok = true
		}
	}
	if !ok {
		return
	}
	ptStr := strconv.FormatInt(int64(pt), 10)
	setFmt := func(key, val string) {
		if val == "" {
			return
		}
		ensureFmtp(md, ptStr, key, val)
	}
	if n.Settings.MaxBitrate > 0 {
		setFmt("x-google-max-bitrate", strconv.FormatUint(n.Settings.MaxBitrate, 10))
	}
	if n.Settings.MinBitrate > 0 {
		setFmt("x-google-min-bitrate", strconv.FormatUint(n.Settings.MinBitrate, 10))
	}
	if n.Settings.StartBitrate > 0 {
		setFmt("x-google-start-bitrate", strconv.FormatUint(n.Settings.StartBitrate, 10))
	}
}

// ensureAttr 在属性列表里插入 a= 行，已有同名键则不重复插入。
func ensureAttr(attrs *[]sdp.Attribute, key, value string) {
	for _, a := range *attrs {
		if strings.EqualFold(a.Key, key) {
			return
		}
	}
	*attrs = append(*attrs, sdp.NewAttribute(key, value))
}

// ensureFmtp 给指定负载类型的 fmtp 追加或新建一条参数，避免重复键。
func ensureFmtp(md *sdp.MediaDescription, pt, param, value string) {
	target := fmt.Sprintf("%s %s=%s", pt, param, value)
	for i, a := range md.Attributes {
		if a.Key != "fmtp" || !strings.HasPrefix(a.Value, pt+" ") {
			continue
		}
		if strings.Contains(a.Value, param+"=") {
			return
		}
		md.Attributes[i].Value = a.Value + ";" + param + "=" + value
		return
	}
	md.Attributes = append(md.Attributes, sdp.NewAttribute("fmtp", target))
}

// FirstAudioCodecName 返回按偏好顺序命中的 offer 音频编码名，供测试断言。
func FirstAudioCodecName(offer *sdp.SessionDescription, prefs []string) string {
	for _, md := range offer.MediaDescriptions {
		if !strings.EqualFold(md.MediaName.Media, "audio") {
			continue
		}
		if pt, ok := pickPayloadType(md, prefs); ok {
			return mediaCodecs(md)[pt]
		}
	}
	return ""
}
