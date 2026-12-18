package media

import "math"

// H.264 SPS 解析的各项上限，数值和官方 ext-codec/H264.cpp 的 getAVCInfo 一致。
const (
	avcMinSPSLen        = 4  // SPS 含 NAL 头至少 4 字节
	avcMaxSPSID         = 31 // seq_parameter_set_id 上限
	avcMaxChromaFormat  = 3  // chroma_format_idc 上限
	avcMaxBitDepthMinus = 6  // bit_depth_*_minus8 上限
	avcMaxLog2FrameNum  = 12 // log2_max_frame_num_minus4 上限
	avcMaxPOCLsb        = 12 // log2_max_pic_order_cnt_lsb_minus4 上限
	avcMaxOffsetRefFrms = 255
	avcMaxRefFrames     = 16 // max_num_ref_frames 上限
	avcSARExtended      = 255
)

// avcHighProfiles 是带 chroma_format_idc 等扩展字段的 profile_idc 集合。
var avcHighProfiles = [...]uint32{100, 110, 122, 244, 44, 83, 86, 118, 128}

// isAVCHighProfile 判断 profile_idc 是否属于带扩展字段的那一组。
func isAVCHighProfile(p uint32) bool {
	for _, v := range avcHighProfiles {
		if v == p {
			return true
		}
	}
	return false
}

// ParseAVCInfo 从带 NAL 头的 H.264 SPS 里解析宽、高、帧率，规则和官方 getAVCInfo 一致：
// 任何越界、非法取值、裁剪后尺寸为 0 都返回 false。解析 VUI 失败也整体判失败，这是官方的行为。
func ParseAVCInfo(sps []byte) (VideoInfo, bool) {
	if len(sps) < avcMinSPSLen || len(sps) > maxParameterSetSize {
		return VideoInfo{}, false
	}
	rbsp := rbspFromNALU(sps[1:])
	if len(rbsp) < 3 {
		return VideoInfo{}, false
	}
	bs := newBitReader(rbsp)
	chroma, ok := parseAVCHeader(bs)
	if !ok {
		return VideoInfo{}, false
	}
	return parseAVCSize(bs, chroma)
}

// parseAVCHeader 解析 SPS 开头到 max_num_ref_frames 为止的字段，返回 chroma_format_idc。
func parseAVCHeader(bs *bitReader) (chroma uint32, ok bool) {
	profile := bs.readBits(8)
	bs.skipBits(16) // 约束标志与 level_idc
	if bs.readUE() > avcMaxSPSID {
		return 0, false
	}
	chroma = 1
	if isAVCHighProfile(profile) {
		if chroma, ok = parseAVCHighProfile(bs); !ok {
			return 0, false
		}
	}
	if bs.readUE() > avcMaxLog2FrameNum {
		return 0, false
	}
	if !parseAVCPOC(bs) {
		return 0, false
	}
	if bs.readUE() > avcMaxRefFrames {
		return 0, false
	}
	bs.skipBits(1) // gaps_in_frame_num_value_allowed_flag
	return chroma, !bs.failed
}

// parseAVCHighProfile 解析高 profile 才有的字段：chroma_format_idc、位深和缩放矩阵。
func parseAVCHighProfile(bs *bitReader) (chroma uint32, ok bool) {
	chroma = bs.readUE()
	if chroma > avcMaxChromaFormat {
		return 0, false
	}
	if chroma == 3 {
		bs.skipBits(1) // separate_colour_plane_flag
	}
	luma := bs.readUE()
	chromaDepth := bs.readUE()
	if luma > avcMaxBitDepthMinus || chromaDepth > avcMaxBitDepthMinus {
		return 0, false
	}
	bs.skipBits(1) // qpprime_y_zero_transform_bypass_flag
	if bs.readBits(1) != 0 {
		skipAVCScalingLists(bs, chroma)
	}
	return chroma, true
}

// skipAVCScalingLists 跳过 SPS 里的缩放矩阵，但要把每个系数读出来推进位置。
// next 的取模规则（含负数补 256）和官方一致。
func skipAVCScalingLists(bs *bitReader, chroma uint32) {
	count := 8
	if chroma == 3 {
		count = 12
	}
	for i := range count {
		if bs.readBits(1) == 0 {
			continue
		}
		size := 64
		if i < 6 {
			size = 16
		}
		last, next := 8, 8
		for range size {
			if next != 0 {
				value := int64(last) + int64(bs.readSE()) + 256
				next = int(value % 256)
				if next < 0 {
					next += 256
				}
			}
			if next != 0 {
				last = next
			}
		}
	}
}

// parseAVCPOC 解析 pic_order_cnt_type 相关字段，取值非法返回 false。
func parseAVCPOC(bs *bitReader) bool {
	switch bs.readUE() {
	case 0:
		return bs.readUE() <= avcMaxPOCLsb
	case 1:
		bs.skipBits(1)
		bs.readSE()
		bs.readSE()
		n := bs.readUE()
		if n > avcMaxOffsetRefFrms {
			return false
		}
		for range n {
			bs.readSE()
		}
		return true
	case 2:
		return true
	default:
		return false
	}
}

// parseAVCSize 解析宽高、裁剪和 VUI 里的帧率。
func parseAVCSize(bs *bitReader, chroma uint32) (VideoInfo, bool) {
	widthMBs := bs.readUE()
	heightMapUnits := bs.readUE()
	frameMbsOnly := bs.readBits(1)
	if frameMbsOnly == 0 {
		bs.skipBits(1) // mb_adaptive_frame_field_flag
	}
	bs.skipBits(1) // direct_8x8_inference_flag
	var crop [4]uint32
	if bs.readBits(1) != 0 {
		for i := range crop {
			crop[i] = bs.readUE()
		}
	}
	w, h, ok := avcDisplaySize(widthMBs, heightMapUnits, frameMbsOnly, chroma, crop)
	if !ok {
		return VideoInfo{}, false
	}
	fps := parseAVCVUI(bs)
	if bs.failed || w <= 0 || h <= 0 {
		return VideoInfo{}, false
	}
	return VideoInfo{Width: w, Height: h, FPS: fps}, true
}

// avcDisplaySize 按裁剪规则算出显示宽高；裁剪后不剩像素或超出 int32 范围返回 false。
func avcDisplaySize(widthMBs, heightMapUnits, frameMbsOnly, chroma uint32, crop [4]uint32) (w, h int, ok bool) {
	cropUnitX, cropUnitY := uint64(1), uint64(2-frameMbsOnly)
	switch chroma {
	case 1:
		cropUnitX, cropUnitY = 2, 2*uint64(2-frameMbsOnly)
	case 2:
		cropUnitX, cropUnitY = 2, uint64(2-frameMbsOnly)
	}
	rawW := (uint64(widthMBs) + 1) * 16
	rawH := (uint64(heightMapUnits) + 1) * 16 * uint64(2-frameMbsOnly)
	cropW := (uint64(crop[0]) + uint64(crop[1])) * cropUnitX
	cropH := (uint64(crop[2]) + uint64(crop[3])) * cropUnitY
	if cropW >= rawW || cropH >= rawH {
		return 0, 0, false
	}
	if rawW-cropW > math.MaxInt32 || rawH-cropH > math.MaxInt32 {
		return 0, 0, false
	}
	return int(rawW - cropW), int(rawH - cropH), true
}

// parseAVCVUI 解析 VUI，返回帧率（没有时序信息为 0）。读取越界会让 bs.failed 置位。
func parseAVCVUI(bs *bitReader) float32 {
	if bs.readBits(1) == 0 { // vui_parameters_present_flag
		return 0
	}
	if bs.readBits(1) != 0 && bs.readBits(8) == avcSARExtended {
		bs.skipBits(32)
	}
	if bs.readBits(1) != 0 {
		bs.skipBits(1) // overscan_appropriate_flag
	}
	if bs.readBits(1) != 0 { // video_signal_type_present_flag
		bs.skipBits(4)
		if bs.readBits(1) != 0 {
			bs.skipBits(24)
		}
	}
	if bs.readBits(1) != 0 { // chroma_loc_info_present_flag
		bs.readUE()
		bs.readUE()
	}
	if bs.readBits(1) == 0 { // timing_info_present_flag
		return 0
	}
	numUnits := bs.readBits(32)
	timeScale := bs.readBits(32)
	bs.skipBits(1) // fixed_frame_rate_flag
	if numUnits > 0 {
		return float32(timeScale) / (2.0 * float32(numUnits))
	}
	return 0
}
