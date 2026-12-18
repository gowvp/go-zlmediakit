// Package media 是流媒体的数据模型：编码名称表、帧、轨道，以及各编码参数集（SPS、VPS、
// AudioSpecificConfig）的解析。对外效果（codec_id、codec_id_name、宽高、帧率、采样率、声道）
// 和官方 ZLMediaKit 一致，金样来自 tools/probes/media。
package media

import "strings"

// CodecID 是编码类型编号，数值和官方 getMediaList 里的 codec_id 一致。
type CodecID int

// 全部编码编号。顺序和数值固定，改动会直接改变 codec_id 的对外取值。
const (
	CodecInvalid CodecID = -1
	CodecH264    CodecID = 0
	CodecH265    CodecID = 1
	CodecAAC     CodecID = 2
	CodecG711A   CodecID = 3
	CodecG711U   CodecID = 4
	CodecOpus    CodecID = 5
	CodecL16     CodecID = 6
	CodecVP8     CodecID = 7
	CodecVP9     CodecID = 8
	CodecAV1     CodecID = 9
	CodecJPEG    CodecID = 10
	CodecH266    CodecID = 11
	CodecTS      CodecID = 12
	CodecPS      CodecID = 13
	CodecMP3     CodecID = 14
	CodecADPCM   CodecID = 15
	CodecSVACV   CodecID = 16
	CodecSVACA   CodecID = 17
	CodecG722    CodecID = 18
	CodecG723    CodecID = 19
	CodecG728    CodecID = 20
	CodecG729    CodecID = 21
	CodecMP2V    CodecID = 22
	CodecMP2A    CodecID = 23
)

// TrackType 是轨道类型，数值和官方 getMediaList 里的 codec_type 一致。
type TrackType int

// 全部轨道类型。TrackTitle 在官方版里只有枚举值，没有编码属于它。
const (
	TrackInvalid     TrackType = -1
	TrackVideo       TrackType = 0
	TrackAudio       TrackType = 1
	TrackTitle       TrackType = 2
	TrackApplication TrackType = 3
)

// invalidName 是未知编码或未知轨道类型的名字，官方版里就是这个字符串。
const invalidName = "invalid"

// codecEntry 描述一个编码：对外名字和所属轨道类型。
type codecEntry struct {
	name  string
	track TrackType
}

// codecTable 按编码编号排列，和官方 Frame.h 的 CODEC_MAP 一一对应。
var codecTable = [...]codecEntry{
	CodecH264:  {"H264", TrackVideo},
	CodecH265:  {"H265", TrackVideo},
	CodecAAC:   {"mpeg4-generic", TrackAudio},
	CodecG711A: {"PCMA", TrackAudio},
	CodecG711U: {"PCMU", TrackAudio},
	CodecOpus:  {"opus", TrackAudio},
	CodecL16:   {"L16", TrackAudio},
	CodecVP8:   {"VP8", TrackVideo},
	CodecVP9:   {"VP9", TrackVideo},
	CodecAV1:   {"AV1", TrackVideo},
	CodecJPEG:  {"JPEG", TrackVideo},
	CodecH266:  {"H266", TrackVideo},
	CodecTS:    {"MP2T", TrackVideo},
	CodecPS:    {"MPEG", TrackVideo},
	CodecMP3:   {"MP3", TrackAudio},
	CodecADPCM: {"ADPCM", TrackAudio},
	CodecSVACV: {"SVACV", TrackVideo},
	CodecSVACA: {"SVACA", TrackAudio},
	CodecG722:  {"G722", TrackAudio},
	CodecG723:  {"G723", TrackAudio},
	CodecG728:  {"G728", TrackAudio},
	CodecG729:  {"G729", TrackAudio},
	CodecMP2V:  {"MPV", TrackVideo},
	CodecMP2A:  {"MPA", TrackAudio},
}

// valid 判断编码编号是否落在编码表内。
func (c CodecID) valid() bool {
	return c >= 0 && int(c) < len(codecTable)
}

// Name 返回编码的对外名字（codec_id_name），未知编码返回 "invalid"，和官方 getCodecName 一致。
func (c CodecID) Name() string {
	if !c.valid() {
		return invalidName
	}
	return codecTable[c].name
}

// TrackType 返回编码所属的轨道类型，未知编码返回 TrackInvalid，和官方 getTrackType 一致。
func (c CodecID) TrackType() TrackType {
	if !c.valid() {
		return TrackInvalid
	}
	return codecTable[c].track
}

// String 返回轨道类型的对外文字，只有 video、audio、application 三种，其余是 "invalid"，
// 和官方 getTrackString 一致（TrackTitle 也是 "invalid"）。
func (t TrackType) String() string {
	switch t {
	case TrackVideo:
		return "video"
	case TrackAudio:
		return "audio"
	case TrackApplication:
		return "application"
	default:
		return invalidName
	}
}

// foldCString 模拟官方 StrCaseCompare：按 C 字符串比较（遇到第一个 NUL 就截断），
// 并且只对 ASCII 字母不区分大小写。官方版用 strcasecmp(a.c_str(), b.c_str())，
// 所以 "H264\x00xyz" 会被当成 "H264"。
func foldCString(s string) string {
	if i := strings.IndexByte(s, 0); i >= 0 {
		s = s[:i]
	}
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// CodecByName 按名字（不区分大小写）查编码，查不到返回 CodecInvalid，和官方 getCodecId(string) 一致。
func CodecByName(name string) CodecID {
	key := foldCString(name)
	for id, e := range codecTable {
		if foldCString(e.name) == key {
			return CodecID(id)
		}
	}
	return CodecInvalid
}

// TrackTypeByName 按名字（不区分大小写）查轨道类型，只认 video、audio、application，
// 其余返回 TrackInvalid，和官方 getTrackType(string) 一致。
func TrackTypeByName(name string) TrackType {
	switch foldCString(name) {
	case "video":
		return TrackVideo
	case "audio":
		return TrackAudio
	case "application":
		return TrackApplication
	default:
		return TrackInvalid
	}
}
