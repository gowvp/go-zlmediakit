package media

import (
	"errors"

	"github.com/bluenviron/mediacommon/v2/pkg/bits"
)

// avcC、hvcC 里的各种固定长度，来自 H.264、H.265 标准。
const (
	// avcRecordLengthSize 是 avcC、hvcC 里 NAL 长度前缀的字节数（lengthSizeMinusOne = 3）。
	avcRecordLengthSize = 4
	// hevcPTLFixedLen 是 profile_tier_level 在没有子层时的字节数。
	hevcPTLFixedLen = 12
	// hevcPTLSubLayerProfileLen 是每个带 profile 的子层多出的字节数。
	hevcPTLSubLayerProfileLen = 11
	// hevcRecordHeaderLen 是 hvcC 固定头部的字节数，之后是各类参数集数组。
	hevcRecordHeaderLen = 23
)

// ErrBadParameterSet 表示 SPS、PPS、VPS 内容太短或语法不对，没法生成解码配置。
var ErrBadParameterSet = errors.New("参数集内容无效，无法生成解码配置")

// avcRecordExtensionProfiles 是 avcC 末尾要带色度格式和位深扩展字段的 profile_idc，和官方 libflv 的判断一致。
var avcRecordExtensionProfiles = [...]byte{100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134}

// unescapeRBSP 去掉 NAL 里的防竞争字节（00 00 03 里的 03），得到可以按位解析的 RBSP。
func unescapeRBSP(nal []byte) []byte {
	out := make([]byte, 0, len(nal))
	zeros := 0
	for _, b := range nal {
		if zeros >= 2 && b == 3 {
			zeros = 0
			continue
		}
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
		out = append(out, b)
	}
	return out
}

// avcExtension 是高档位 avcC 末尾 4 字节的扩展字段：chroma_format_idc、bit_depth_luma_minus8、bit_depth_chroma_minus8、
// numOfSequenceParameterSetExt。官方 mpeg4_avc_decoder_configuration_record_save 写它们用的是 mpeg4_avc_t 里的同名成员，
// 而整个 libflv 没有任何地方给这三个成员赋值（h264_annexbtomp4 只填 profile、level、SPS、PPS），所以恒为 0，
// 写出来就是固定的 fc f8 f8 00，和 SPS 里真实的色度格式、位深无关（官方版录制的 High 4:2:0 样片实测也是 fc f8 f8 00）。
var avcExtension = [...]byte{0xFC, 0xF8, 0xF8, 0}

// AVCConfig 用 SPS、PPS（都不带起始码）生成 avcC 盒子的内容（AVCDecoderConfigurationRecord）。
// 高档位（High 等）的末尾带 avcExtension，规则和官方 mpeg4_avc_decoder_configuration_record_save 一致。
func AVCConfig(sps, pps []byte) ([]byte, error) {
	if len(sps) < 4 || len(pps) == 0 {
		return nil, ErrBadParameterSet
	}
	out := []byte{1, sps[1], sps[2], sps[3], 0xFC | (avcRecordLengthSize - 1), 0xE1}
	out = append(out, byte(len(sps)>>8), byte(len(sps)))
	out = append(out, sps...)
	out = append(out, 1, byte(len(pps)>>8), byte(len(pps)))
	out = append(out, pps...)
	if avcRecordHasExtension(sps[1]) {
		out = append(out, avcExtension[:]...)
	}
	return out, nil
}

// avcRecordHasExtension 判断 profile_idc 是否属于 avcC 末尾带扩展字段的那一组。
// 它和 SPS 解析里判断「有 chroma_format_idc」用的名单不同：官方这两处的名单本来就不一样。
func avcRecordHasExtension(profile byte) bool {
	for _, p := range avcRecordExtensionProfiles {
		if p == profile {
			return true
		}
	}
	return false
}

// hevcProfile 是 hvcC 头部里从 profile_tier_level 取出的字段。
type hevcProfile struct {
	spaceTierIdc   byte
	compat         [4]byte
	constraint     [6]byte
	level          byte
	chromaFormat   byte
	lumaDepth      byte
	chromaDepth    byte
	temporalLayers byte
	temporalNested byte
}

// parseHEVCPTL 解析 profile_tier_level，返回它占的字节数；子层标志不全时返回 0。
func parseHEVCPTL(p []byte, maxSubLayersMinus1 int, out *hevcProfile) int {
	if len(p) < hevcPTLFixedLen {
		return 0
	}
	out.spaceTierIdc = p[0]
	copy(out.compat[:], p[1:5])
	copy(out.constraint[:], p[5:11])
	out.level = p[11]
	if maxSubLayersMinus1 < 1 {
		return hevcPTLFixedLen
	}
	n := hevcPTLFixedLen + 2
	if len(p) < n {
		return 0
	}
	for i := range maxSubLayersMinus1 {
		if p[hevcPTLFixedLen+i/4]>>(7-(i%4)*2)&1 != 0 {
			n += hevcPTLSubLayerProfileLen
		}
		if p[hevcPTLFixedLen+i/4]>>(6-(i%4)*2)&1 != 0 {
			n++
		}
	}
	if len(p) < n {
		return 0
	}
	return n
}

// parseHEVCVPS 读 VPS 里的时域层数和嵌套标志，同时取一份 profile_tier_level。
func parseHEVCVPS(vps []byte, out *hevcProfile) error {
	rbsp := unescapeRBSP(vps)
	if len(rbsp) < 18 {
		return ErrBadParameterSet
	}
	maxSub := int(rbsp[3]>>1) & 0x07
	out.temporalLayers = byte(maxSub + 1)
	out.temporalNested = rbsp[3] & 1
	if parseHEVCPTL(rbsp[6:], maxSub, out) == 0 {
		return ErrBadParameterSet
	}
	return nil
}

// HEVCProfileTierLevel 只读取 SDP 需要的 SPS 主层信息，避免创建整份 hvcC 或误用 VPS 中的参数。
func HEVCProfileTierLevel(sps []byte) (profile, tier, level byte, ok bool) {
	rbsp := unescapeRBSP(sps)
	var p hevcProfile
	if len(rbsp) < hevcMinParamLen || parseHEVCPTL(rbsp[hevcMinParamLen:], int(rbsp[2]>>1)&7, &p) == 0 {
		return 0, 0, 0, false
	}
	return p.spaceTierIdc & 31, p.spaceTierIdc >> 5 & 1, p.level, true
}

// parseHEVCRecordSPS 读 SPS 里的 profile_tier_level、色度格式和位深（会覆盖 VPS 里取到的 profile）。
func parseHEVCRecordSPS(sps []byte, out *hevcProfile) error {
	rbsp := unescapeRBSP(sps)
	if len(rbsp) < 15 {
		return ErrBadParameterSet
	}
	n := parseHEVCPTL(rbsp[3:], int(rbsp[2]>>1)&0x07, out)
	if n == 0 {
		return ErrBadParameterSet
	}
	pos := (n + 3) * 8
	// sps_id、chroma_format_idc、图像宽度依次读出，chroma 为 3 时宽度前多一位 separate_colour_plane_flag
	for i := range 3 {
		v, err := bits.ReadGolombUnsigned(rbsp, &pos)
		if err != nil {
			return ErrBadParameterSet
		}
		if i == 1 {
			out.chromaFormat = byte(v)
			if v == 3 {
				pos++
			}
		}
	}
	return parseHEVCDepth(rbsp, pos, out)
}

// parseHEVCDepth 从图像宽高之后读一致性窗口和位深：pos 指向 pic_width_in_luma_samples 之后的位置。
func parseHEVCDepth(rbsp []byte, pos int, out *hevcProfile) error {
	if _, err := bits.ReadGolombUnsigned(rbsp, &pos); err != nil { // pic_height_in_luma_samples
		return ErrBadParameterSet
	}
	window, err := bits.ReadFlag(rbsp, &pos)
	if err != nil {
		return ErrBadParameterSet
	}
	if window {
		for range 4 {
			if _, err := bits.ReadGolombUnsigned(rbsp, &pos); err != nil {
				return ErrBadParameterSet
			}
		}
	}
	luma, errL := bits.ReadGolombUnsigned(rbsp, &pos)
	chroma, errC := bits.ReadGolombUnsigned(rbsp, &pos)
	if errL != nil || errC != nil {
		return ErrBadParameterSet
	}
	out.lumaDepth, out.chromaDepth = byte(luma), byte(chroma)
	return nil
}

// HEVCConfig 用 VPS、SPS、PPS（都不带起始码）生成 hvcC 盒子的内容（HEVCDecoderConfigurationRecord），
// 字段取法和官方 mpeg4_hevc_decoder_configuration_record_save 一致：参数集按 VPS、SPS、PPS 三组排列。
func HEVCConfig(vps, sps, pps []byte) ([]byte, error) {
	if len(vps) < 3 || len(sps) < 3 || len(pps) < 3 {
		return nil, ErrBadParameterSet
	}
	var p hevcProfile
	if err := parseHEVCVPS(vps, &p); err != nil {
		return nil, err
	}
	if err := parseHEVCRecordSPS(sps, &p); err != nil {
		return nil, err
	}
	out := make([]byte, 0, hevcRecordHeaderLen+len(vps)+len(sps)+len(pps)+15)
	out = append(out, 1, p.spaceTierIdc)
	out = append(out, p.compat[:]...)
	out = append(out, p.constraint[:]...)
	out = append(out, p.level, 0xF0, 0, 0xFC, 0xFC|p.chromaFormat, 0xF8|p.lumaDepth, 0xF8|p.chromaDepth, 0, 0)
	out = append(out, (p.temporalLayers&0x07)<<3|(p.temporalNested&1)<<2|(avcRecordLengthSize-1), 3)
	for _, set := range []struct {
		typ byte
		nal []byte
	}{{h265NALVPS, vps}, {h265NALSPS, sps}, {h265NALPPS, pps}} {
		out = append(out, 0x80|set.typ, 0, 1, byte(len(set.nal)>>8), byte(len(set.nal)))
		out = append(out, set.nal...)
	}
	return out, nil
}
