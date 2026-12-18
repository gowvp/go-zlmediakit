package media

import "math"

// H.265 VPS/SPS 解析的各项上限，数值和官方 ext-codec/H265.cpp 一致。
const (
	hevcMinParamLen      = 3  // 参数集含 2 字节 NAL 头，至少 3 字节才继续解析
	hevcMaxSubLayersM1   = 6  // sps/vps_max_sub_layers_minus1 上限
	hevcMaxSPSID         = 15 // sps_seq_parameter_set_id 上限
	hevcMaxChromaFormat  = 3  // chroma_format_idc 上限
	hevcMaxBitDepthMinus = 8  // bit_depth_*_minus8 上限
	hevcMaxPOCLsb        = 12 // log2_max_pic_order_cnt_lsb_minus4 上限
	hevcMaxCbSize        = 3  // 两个亮度编码块尺寸字段的上限
	hevcMaxShortTermRPS  = 64 // 短期参考图像集个数上限
	hevcMaxDeltaPOCs     = 32 // 单个参考图像集的 delta POC 个数上限
	hevcMaxRPSEntries    = 16 // num_negative/positive_pics 必须小于这个值
	hevcMaxLongTerm      = 32 // 长期参考图像个数上限
	hevcMaxLayerSets     = 1023
	hevcSARExtended      = 255
)

// hevcSubLayerFlags 记录 profile_tier_level 里每个子层是否带 profile、level 信息。
type hevcSubLayerFlags struct {
	profile, level bool
}

// skipProfileTierLevel 跳过 profile_tier_level。普通 profile 段共 88 位，后面是 8 位 level，
// 然后是每个子层的标志、对齐位和各子层的 profile、level 段，和官方 skip_profile_tier_level 一致。
func (b *bitReader) skipProfileTierLevel(profilePresent bool, maxSubLayersMinus1 int) {
	if profilePresent {
		b.skipBits(2 + 1 + 5) // profile_space、tier_flag、profile_idc
		b.skipBits(32)        // profile_compatibility_flag
		b.skipBits(4)         // progressive 等 4 个标志
		b.skipBits(44)        // reserved_zero_44bits
	}
	b.skipBits(8) // general_level_idc
	flags := make([]hevcSubLayerFlags, maxSubLayersMinus1)
	for i := range flags {
		flags[i].profile = b.readBits(1) != 0
		flags[i].level = b.readBits(1) != 0
	}
	if maxSubLayersMinus1 > 0 {
		for i := maxSubLayersMinus1; i < 8; i++ {
			b.skipBits(2)
		}
	}
	for _, f := range flags {
		if f.profile {
			b.skipBits(2 + 1 + 5 + 32 + 4 + 44)
		}
		if f.level {
			b.skipBits(8)
		}
	}
}

// ParseHEVCInfo 解析 H.265 的宽、高、帧率，规则和官方 getHEVCInfo 一致：
// VPS 长度大于 2 才尝试取帧率（失败不影响结果）；SPS 长度不超过 2 或解析失败整体失败；
// VPS 里有帧率就用它，否则才取 SPS VUI 里的帧率。
func ParseHEVCInfo(vps, sps []byte) (VideoInfo, bool) {
	var fps float32
	if len(vps) > 2 {
		if v, ok := parseHEVCVPSFps(vps, fps); ok {
			fps = v
		}
	}
	if len(sps) <= 2 {
		return VideoInfo{}, false
	}
	return parseHEVCSPS(sps, fps)
}

// parseHEVCVPSFps 只读取 VPS 里到 timing_info 为止的字段，返回帧率 num/den 形式的结果；
// 没有 timing_info 或 num_units 为 0 时原样返回传入的 fps。失败时第二个返回值为 false。
func parseHEVCVPSFps(data []byte, fps float32) (float32, bool) {
	if len(data) < hevcMinParamLen || len(data) > maxParameterSetSize {
		return fps, false
	}
	bs := newBitReader(rbspFromNALU(data))
	bs.skipBits(16)        // NAL 头
	bs.skipBits(4 + 2 + 6) // vps_id、base_layer 两个标志、vps_max_layers_minus1
	maxSubLayers := int(bs.readBits(3))
	if maxSubLayers > hevcMaxSubLayersM1 {
		return fps, false
	}
	bs.skipBits(1 + 16) // temporal_id_nesting、reserved_0xffff
	bs.skipProfileTierLevel(true, maxSubLayers)
	skipHEVCSubLayerOrdering(bs, maxSubLayers)
	maxLayerID := bs.readBits(6)
	layerSets := bs.readUE()
	layerFlags := uint64(layerSets) * (uint64(maxLayerID) + 1)
	if layerSets > hevcMaxLayerSets || layerFlags > uint64(max(bs.bitsLeft(), 0)) {
		return fps, false
	}
	bs.skipBits(int(layerFlags))
	if bs.readBits(1) != 0 { // vps_timing_info_present_flag
		numUnits := bs.readBits(32)
		timeScale := bs.readBits(32)
		if numUnits > 0 {
			fps = float32(timeScale) / float32(numUnits)
		}
	}
	return fps, !bs.failed
}

// skipHEVCSubLayerOrdering 跳过 VPS、SPS 里相同形式的子层排序信息（每组三个 ue）。
func skipHEVCSubLayerOrdering(bs *bitReader, maxSubLayersMinus1 int) {
	start := maxSubLayersMinus1
	if bs.readBits(1) != 0 {
		start = 0
	}
	for range maxSubLayersMinus1 - start + 1 {
		bs.readUE()
		bs.readUE()
		bs.readUE()
	}
}

// parseHEVCSPS 解析 SPS 的宽高；initFPS 是 VPS 已经给出的帧率，SPS VUI 只在它不大于 0 时补充。
func parseHEVCSPS(data []byte, initFPS float32) (VideoInfo, bool) {
	if len(data) < hevcMinParamLen || len(data) > maxParameterSetSize {
		return VideoInfo{}, false
	}
	bs := newBitReader(rbspFromNALU(data))
	bs.skipBits(16 + 4) // NAL 头、sps_video_parameter_set_id
	maxSubLayers := int(bs.readBits(3))
	if maxSubLayers > hevcMaxSubLayersM1 {
		return VideoInfo{}, false
	}
	bs.skipBits(1) // sps_temporal_id_nesting_flag
	bs.skipProfileTierLevel(true, maxSubLayers)
	if bs.readUE() > hevcMaxSPSID {
		return VideoInfo{}, false
	}
	w, h, ok := parseHEVCPicSize(bs)
	if !ok {
		return VideoInfo{}, false
	}
	if !skipHEVCSPSBody(bs, maxSubLayers) {
		return VideoInfo{}, false
	}
	fps := parseHEVCVUI(bs, initFPS)
	if bs.failed {
		return VideoInfo{}, false
	}
	return VideoInfo{Width: w, Height: h, FPS: fps}, true
}

// parseHEVCPicSize 解析 chroma_format_idc、图像宽高和一致性窗口裁剪，返回最终的宽高。
func parseHEVCPicSize(bs *bitReader) (w, h int, ok bool) {
	chroma := bs.readUE()
	if chroma > hevcMaxChromaFormat {
		return 0, 0, false
	}
	if chroma == 3 {
		bs.skipBits(1) // separate_colour_plane_flag
	}
	picW := bs.readUE()
	picH := bs.readUE()
	if bs.readBits(1) != 0 { // conformance_window_flag
		subW, subH := uint64(1), uint64(1)
		if chroma == 1 || chroma == 2 {
			subW = 2
		}
		if chroma == 1 {
			subH = 2
		}
		left := uint64(bs.readUE()) * subW
		right := uint64(bs.readUE()) * subW
		top := uint64(bs.readUE()) * subH
		bottom := uint64(bs.readUE()) * subH
		cropW, cropH := left+right, top+bottom
		if cropW >= uint64(picW) || cropH >= uint64(picH) {
			return 0, 0, false
		}
		picW -= uint32(cropW)
		picH -= uint32(cropH)
	}
	if picW == 0 || picH == 0 || picW > math.MaxInt32 || picH > math.MaxInt32 {
		return 0, 0, false
	}
	return int(picW), int(picH), true
}

// skipHEVCSPSBody 跳过宽高之后、VUI 之前的字段，同时检查官方限定的各项上限。
func skipHEVCSPSBody(bs *bitReader, maxSubLayersMinus1 int) bool {
	if bs.readUE() > hevcMaxBitDepthMinus || bs.readUE() > hevcMaxBitDepthMinus {
		return false
	}
	log2MaxPOCLsbMinus4 := bs.readUE()
	if log2MaxPOCLsbMinus4 > hevcMaxPOCLsb {
		return false
	}
	skipHEVCSubLayerOrdering(bs, maxSubLayersMinus1)
	minCb := bs.readUE()
	diffCb := bs.readUE()
	if minCb > hevcMaxCbSize || diffCb > hevcMaxCbSize {
		return false
	}
	for range 4 {
		bs.readUE() // 变换块尺寸与层级深度
	}
	skipHEVCScalingList(bs)
	bs.skipBits(2)           // amp_enabled_flag、sample_adaptive_offset_enabled_flag
	if bs.readBits(1) != 0 { // pcm_enabled_flag
		bs.skipBits(8)
		bs.readUE()
		bs.readUE()
		bs.skipBits(1)
	}
	if !skipHEVCShortTermRPS(bs) {
		return false
	}
	return skipHEVCLongTerm(bs, int(log2MaxPOCLsbMinus4)+4)
}

// skipHEVCScalingList 跳过 SPS 里的缩放列表，只推进读取位置。
func skipHEVCScalingList(bs *bitReader) {
	if bs.readBits(1) == 0 || bs.readBits(1) == 0 { // scaling_list_enabled_flag、sps_scaling_list_data_present_flag
		return
	}
	for sizeID := range 4 {
		matrices := 6
		if sizeID == 3 {
			matrices = 2
		}
		for range matrices {
			if bs.readBits(1) == 0 {
				bs.readUE() // scaling_list_pred_matrix_id_delta
				continue
			}
			coefNum := min(64, 1<<(4+(sizeID<<1)))
			if sizeID > 1 {
				bs.readSE() // scaling_list_dc_coef_minus8
			}
			for range coefNum {
				bs.readSE()
			}
		}
	}
}

// skipHEVCShortTermRPS 跳过短期参考图像集，个数、派生计数超过官方上限返回 false。
func skipHEVCShortTermRPS(bs *bitReader) bool {
	count := bs.readUE()
	if count > hevcMaxShortTermRPS {
		return false
	}
	var prevDeltaPOCs uint32
	for i := range count {
		if i != 0 && bs.readBits(1) != 0 { // inter_ref_pic_set_prediction_flag
			bs.skipBits(1)
			bs.readUE()
			var cnt uint32
			for range prevDeltaPOCs + 1 {
				used := bs.readBits(1) != 0
				use := !used && bs.readBits(1) != 0
				if used || use {
					cnt++
				}
			}
			if cnt > hevcMaxDeltaPOCs {
				return false
			}
			prevDeltaPOCs = cnt
			continue
		}
		numNeg := bs.readUE()
		numPos := bs.readUE()
		if numNeg >= hevcMaxRPSEntries || numPos >= hevcMaxRPSEntries {
			return false
		}
		prevDeltaPOCs = numNeg + numPos
		for range prevDeltaPOCs {
			bs.readUE()
			bs.skipBits(1)
		}
	}
	return true
}

// skipHEVCLongTerm 跳过长期参考图像字段，个数超过上限返回 false。
func skipHEVCLongTerm(bs *bitReader, pocLsbBits int) bool {
	if bs.readBits(1) != 0 { // long_term_ref_pics_present_flag
		n := bs.readUE()
		if n > hevcMaxLongTerm {
			return false
		}
		for range n {
			bs.skipBits(pocLsbBits)
			bs.skipBits(1)
		}
	}
	bs.skipBits(2) // sps_temporal_mvp_enabled_flag、strong_intra_smoothing_enabled_flag
	return true
}

// parseHEVCVUI 解析 VUI，返回帧率：已有帧率大于 0 就保持不变，否则用 VUI 的时序信息。
func parseHEVCVUI(bs *bitReader, fps float32) float32 {
	if bs.readBits(1) == 0 { // vui_parameters_present_flag
		return fps
	}
	if bs.readBits(1) != 0 && bs.readBits(8) == hevcSARExtended {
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
	bs.skipBits(3)           // neutral_chroma_indication、field_seq、frame_field_info_present
	if bs.readBits(1) != 0 { // default_display_window_flag
		for range 4 {
			bs.readUE()
		}
	}
	if bs.readBits(1) != 0 { // vui_timing_info_present_flag
		numUnits := bs.readBits(32)
		timeScale := bs.readBits(32)
		if numUnits > 0 && fps <= 0 {
			fps = float32(timeScale) / float32(numUnits)
		}
	}
	return fps
}
