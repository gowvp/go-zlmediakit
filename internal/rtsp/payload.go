package rtsp

import "github.com/gowvp/go-zlmediakit/internal/media"

// videoClockRate 是视频段没有时钟频率时的默认值。
const videoClockRate = 90000

// payloadInfo 是 RFC 3551 静态负载类型表的一项。
type payloadInfo struct {
	clockRate int
	channels  int
	// codec 是官方版认得的编码；表里有但官方没有对应编码的是 CodecInvalid（如 GSM、DVI4、L16 立体声）。
	codec media.CodecID
}

// staticPayloads 是官方 RTP_PT_MAP 的内容：静态负载类型号对应的时钟频率、声道数和编码。
// 没有 rtpmap 的 SDP 靠它认编码。
var staticPayloads = map[int]payloadInfo{
	0:  {8000, 1, media.CodecG711U},
	3:  {8000, 1, media.CodecInvalid},
	4:  {8000, 1, media.CodecG723},
	5:  {8000, 1, media.CodecInvalid},
	6:  {16000, 1, media.CodecInvalid},
	7:  {8000, 1, media.CodecInvalid},
	8:  {8000, 1, media.CodecG711A},
	9:  {16000, 1, media.CodecG722},
	10: {44100, 2, media.CodecInvalid},
	11: {44100, 1, media.CodecInvalid},
	12: {8000, 1, media.CodecInvalid},
	13: {8000, 1, media.CodecInvalid},
	14: {44100, 2, media.CodecMP3},
	15: {8000, 1, media.CodecG728},
	16: {11025, 1, media.CodecInvalid},
	17: {22050, 1, media.CodecInvalid},
	18: {8000, 1, media.CodecG729},
	25: {90000, 1, media.CodecInvalid},
	26: {90000, 1, media.CodecJPEG},
	28: {90000, 1, media.CodecInvalid},
	31: {90000, 1, media.CodecInvalid},
	32: {90000, 1, media.CodecMP2V},
	33: {90000, 1, media.CodecTS},
	34: {90000, 1, media.CodecInvalid},
}

// staticChannels 返回静态负载类型的声道数，表里没有的按 1 算（和官方一致）。
func staticChannels(pt int) int {
	if p, ok := staticPayloads[pt]; ok {
		return p.channels
	}
	return 1
}
