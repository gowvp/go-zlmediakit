package flvpatch

import "encoding/hex"

// Variant 是一个 AAC 配置变体：名字用在金样文件名和用例名里，Config 是要放进序列头的字节。
type Variant struct {
	Name   string
	Config []byte
}

// variantHex 是对照实验用的 AAC 配置（十六进制），名字里的数字是字节数：
// 前 2 字节 1208 是 44100Hz 单声道 AAC-LC；len5 是 ffmpeg 从 MP4 转出的真实形态（带 56e5 00 扩展）；
// sbr 开头的 2b92 是 AOT=5（SBR）的显式层次写法，用来区分「取前 2 字节」和「解析后重新生成」；
// main_22k、lc48_st 是 2 字节的标准配置，检查重新生成时目标档次、采样率、声道数是否原样保留。
// 声明 8 声道的 1138 也不放进来：官方版对它多录出一个 9 字节的样本（esds 内容和 Go 版一致，只是样本多一个），原因没查清，
// 单独记录在 conformance 的 TestMP4Write_ch8Quirk 和 docs/deviations.md，不属于配置盒子规则；
// 4 字节的 120856e5 不放进来：官方版解析它失败，推流在第一帧时被断开（Assertion failed: Invalid adts config），录不出文件。
var variantHex = []struct{ name, cfg string }{
	{"len2", "1208"},
	{"len3", "120856"},
	{"len5", "120856e500"},
	{"len7", "120856e500aabb"},
	{"sbr4", "2b920800"},
	{"sbr6", "2b920800aabb"},
	{"main_22k", "0b88"},
	{"lc48_st", "1190"},
}

// AACConfigVariants 返回 AAC 配置对照实验的全部变体（每次返回新的切片，调用方可以随意修改）。
func AACConfigVariants() []Variant {
	out := make([]Variant, 0, len(variantHex))
	for _, v := range variantHex {
		cfg, err := hex.DecodeString(v.cfg)
		if err != nil {
			panic("flvpatch: 变体表里的十六进制非法: " + v.name) // 编译期常量表写错，只能是程序员的错
		}
		out = append(out, Variant{Name: v.name, Config: cfg})
	}
	return out
}
