// Package flvpatch 改写 FLV 文件里 AAC 序列头（AudioSpecificConfig）的字节，
// 用来构造「推流端送来各种长度、各种内容的 AAC 配置」这类对照官方版的黑盒实验输入。
package flvpatch

import (
	"errors"
	"fmt"
)

// FLV 布局里用到的固定值。
const (
	flvHeaderLen    = 9  // FLV 文件头长度
	prevTagSizeLen  = 4  // 每个标签后面的 PreviousTagSize 字段长度
	tagHeaderLen    = 11 // 标签头长度
	tagTypeAudio    = 8  // 音频标签类型
	soundFormatAAC  = 10 // 声音格式：AAC
	aacPacketSeqHdr = 0  // AAC 包类型：序列头
	// aacTagPrefix 是 AAC 序列头标签内容的前两个字节：0xAF（AAC、44kHz、16 位、立体声标志）和包类型 0。
	aacTagPrefix = 0xAF
	// maxTagBody 是 FLV 标签内容长度字段（3 字节）能表示的最大值。
	maxTagBody = 1<<24 - 1
)

// ErrNoAACConfig 表示文件里没有 AAC 序列头标签。
var ErrNoAACConfig = errors.New("flvpatch: 文件里没有 AAC 序列头")

// location 是 AAC 序列头标签在文件里的位置。
type location struct {
	tagStart int // 标签头起点
	cfgStart int // 配置字节起点（跳过 2 字节的音频头）
	cfgEnd   int // 配置字节终点（不含）
}

// find 在 FLV 数据里找第一个 AAC 序列头标签。
// 只认标签头里声明的长度，长度越界时返回错误，不做猜测。
func find(flv []byte) (location, error) {
	if len(flv) < flvHeaderLen+prevTagSizeLen || string(flv[:3]) != "FLV" {
		return location{}, errors.New("flvpatch: 不是 FLV 文件")
	}
	pos := flvHeaderLen + prevTagSizeLen
	for pos+tagHeaderLen <= len(flv) {
		size := int(flv[pos+1])<<16 | int(flv[pos+2])<<8 | int(flv[pos+3])
		start := pos + tagHeaderLen
		if start+size > len(flv) {
			return location{}, fmt.Errorf("flvpatch: 位置 %d 的标签长度 %d 越界", pos, size)
		}
		if flv[pos] == tagTypeAudio && size >= 2 && flv[start]>>4 == soundFormatAAC && flv[start+1] == aacPacketSeqHdr {
			return location{tagStart: pos, cfgStart: start + 2, cfgEnd: start + size}, nil
		}
		pos = start + size + prevTagSizeLen
	}
	return location{}, ErrNoAACConfig
}

// ReadAACConfig 返回文件里第一个 AAC 序列头里的配置字节（副本）。
func ReadAACConfig(flv []byte) ([]byte, error) {
	loc, err := find(flv)
	if err != nil {
		return nil, err
	}
	return append([]byte(nil), flv[loc.cfgStart:loc.cfgEnd]...), nil
}

// ReplaceAACConfig 把第一个 AAC 序列头里的配置字节换成 cfg，同步修正标签长度和后面的 PreviousTagSize。
// 其余标签原样保留；cfg 可以是任意长度（包括官方版不认的），用来做对照实验。
// 序列头标签后面的 PreviousTagSize 不足 4 字节（文件被截断）时返回错误，不改写。
func ReplaceAACConfig(flv, cfg []byte) ([]byte, error) {
	if len(cfg)+2 > maxTagBody {
		return nil, errors.New("flvpatch: 配置过长")
	}
	loc, err := find(flv)
	if err != nil {
		return nil, err
	}
	if loc.cfgEnd+prevTagSizeLen > len(flv) {
		return nil, fmt.Errorf("flvpatch: 序列头标签后面的 PreviousTagSize 被截断（缺 %d 字节）", loc.cfgEnd+prevTagSizeLen-len(flv))
	}
	oldBody := flv[loc.tagStart+tagHeaderLen : loc.cfgEnd]
	body := append([]byte{oldBody[0], aacPacketSeqHdr}, cfg...)
	out := make([]byte, 0, len(flv)+len(cfg))
	out = append(out, flv[:loc.tagStart]...)
	hdr := append([]byte(nil), flv[loc.tagStart:loc.tagStart+tagHeaderLen]...)
	hdr[1], hdr[2], hdr[3] = byte(len(body)>>16), byte(len(body)>>8), byte(len(body))
	out = append(out, hdr...)
	out = append(out, body...)
	total := tagHeaderLen + len(body)
	out = append(out, byte(total>>24), byte(total>>16), byte(total>>8), byte(total))
	// 原来的 PreviousTagSize 紧跟在旧标签后面，跳过它再接后面的内容
	out = append(out, flv[loc.cfgEnd+prevTagSizeLen:]...)
	return out, nil
}
