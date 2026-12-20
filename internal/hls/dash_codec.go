package hls

import (
	"encoding/binary"
	"fmt"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// dashCodec 从录制器接受的轨道中提取播放器做能力判断需要的编码标识。
// 配置不足时沿用官方 DashCodec.h 的默认值，避免把不完整的序列头当作真实参数。
// 同一份编码映射集中在一个 switch 中方便逐项核对，因此保留超过 40 行的分支。
func dashCodec(t media.Track) string {
	var data []byte
	if extra, ok := t.(interface{ ExtraData() []byte }); ok {
		data = extra.ExtraData()
	}
	switch t.Codec() {
	case media.CodecH264:
		if len(data) < 4 {
			return "avc1.4d001f"
		}
		return fmt.Sprintf("avc1.%x", data[1:4])
	case media.CodecH265:
		return dashHEVC(data)
	case media.CodecAAC:
		if len(data) < 2 {
			return "mp4a.40.2"
		}
		return fmt.Sprintf("mp4a.40.%d", data[0]>>3)
	case media.CodecAV1:
		if len(data) < 3 {
			return "av01.0.01M.08"
		}
		depth := 8 + 2*((data[2]>>6)&1) + 2*((data[2]>>5)&1)
		return fmt.Sprintf("av01.%d.%02d%c.%02d", data[1]>>5, data[1]&31, "MH"[data[2]>>7], depth)
	case media.CodecOpus:
		return "opus"
	case media.CodecG711A:
		return "pcma"
	case media.CodecG711U:
		return "pcmu"
	case media.CodecMP3:
		return "mp4a.6b"
	case media.CodecVP8:
		return "vp8"
	case media.CodecVP9:
		return "vp9"
	}
	return ""
}

// dashHEVC 按 hvcC 中的档次、兼容性和约束位拼接标识，保留官方省略十六进制末尾零的格式。
func dashHEVC(data []byte) string {
	if len(data) < 13 {
		return "hvc1.1.6.L120.B0"
	}
	profile := []string{"", "A", "B", "C"}[data[1]>>6]
	tier := "LH"[(data[1]>>5)&1]
	compatibility := binary.BigEndian.Uint32(data[2:6])
	constraints := binary.BigEndian.Uint64(data[4:12]) & 0xffffffffffff
	return fmt.Sprintf("hvc1.%s%d.%s.%c%d.%s", profile, data[1]&31, dashHex(uint64(compatibility)), tier, data[12], dashHex(constraints))
}

// dashHex 按官方格式去掉末尾的零，数值为零时保留一位。
func dashHex(n uint64) string {
	if n == 0 {
		return "0"
	}
	return strings.TrimRight(fmt.Sprintf("%X", n), "0")
}
