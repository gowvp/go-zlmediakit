package probe

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
)

const (
	// nalLengthPrefixSize 是 MP4/FLV 里 NAL 长度前缀的字节数（实测样片均为 4）。
	nalLengthPrefixSize = 4

	// H.264 NAL 类型。
	h264NALSPS = 7
	h264NALPPS = 8
	// H.265 NAL 类型。
	h265NALVPS = 32
	h265NALSPS = 33
	h265NALPPS = 34
)

// nalHeaderType 取出一个 NAL 头字节里的类型号：H.264 是低 5 位，H.265 是 (b>>1)&0x3f。
func nalHeaderType(codec string, b byte) (int, error) {
	switch codec {
	case "h264":
		return int(b & 0x1f), nil
	case "hevc", "h265":
		return int(b>>1) & 0x3f, nil
	}
	return 0, fmt.Errorf("不支持的编码 %q", codec)
}

// NALTypes 按出现顺序列出一个包里每个 NAL 的类型。
// 先按“4 字节长度前缀恰好吃完整个包”判断；不是的话再按 AnnexB（00 00 01 或 00 00 00 01 起始码）解析；都不是就报错。
func NALTypes(codec string, data []byte) ([]int, error) {
	if _, err := nalHeaderType(codec, 0); err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, errors.New("包数据为空")
	}
	if headers, ok := lengthPrefixed(data); ok {
		return typesOf(codec, headers)
	}
	if headers, ok := annexB(data); ok {
		return typesOf(codec, headers)
	}
	return nil, errors.New("既不是 AnnexB 也不是 4 字节长度前缀")
}

// typesOf 把每个 NAL 的头字节转成类型号。
func typesOf(codec string, headers []byte) ([]int, error) {
	out := make([]int, 0, len(headers))
	for _, h := range headers {
		t, err := nalHeaderType(codec, h)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// lengthPrefixed 尝试按 4 字节长度前缀拆分，返回每个 NAL 的头字节；长度越界、为 0 或没有恰好吃完都算失败。
func lengthPrefixed(data []byte) ([]byte, bool) {
	var headers []byte
	for pos := 0; pos < len(data); {
		if len(data)-pos < nalLengthPrefixSize {
			return nil, false
		}
		n := int(binary.BigEndian.Uint32(data[pos:]))
		pos += nalLengthPrefixSize
		if n == 0 || n > len(data)-pos {
			return nil, false
		}
		headers = append(headers, data[pos])
		pos += n
	}
	return headers, len(headers) > 0
}

// annexB 在数据里找 00 00 01 起始码（4 字节起始码的前导 0 被当成上一个 NAL 的尾零），返回每个起始码后的头字节。
func annexB(data []byte) ([]byte, bool) {
	var headers []byte
	for i := 0; i+3 < len(data); {
		if data[i] == 0 && data[i+1] == 0 && data[i+2] == 1 {
			headers = append(headers, data[i+3])
			i += 3
			continue
		}
		i++
	}
	return headers, len(headers) > 0
}

// HasParameterSets 判断一个视频包里是否带齐参数集：H.264 要 SPS 和 PPS，H.265 要 VPS、SPS 和 PPS。
func HasParameterSets(codec string, data []byte) (bool, error) {
	types, err := NALTypes(codec, data)
	if err != nil {
		return false, err
	}
	var need []int
	if codec == "h264" {
		need = []int{h264NALSPS, h264NALPPS}
	} else {
		need = []int{h265NALVPS, h265NALSPS, h265NALPPS}
	}
	for _, n := range need {
		if !slices.Contains(types, n) {
			return false, nil
		}
	}
	return true, nil
}
