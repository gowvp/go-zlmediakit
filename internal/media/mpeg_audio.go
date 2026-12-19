package media

// MPEGAudioInfo 是从 MPEG 音频帧头里解析出的长度和时基。
type MPEGAudioInfo struct {
	FrameSize       int
	Channels        int
	SampleRate      int
	SamplesPerFrame int
}

// ParseMPEGAudioFrame 解析 MP3/MP2 帧头，帧不够长时返回 false。
// 允许超长：需要集中解析 MPEG 头部版本、层级、码率与采样率换算帧尺寸。
func ParseMPEGAudioFrame(data []byte) (MPEGAudioInfo, bool) {
	if len(data) < 4 || data[0] != 0xFF || data[1]&0xE0 != 0xE0 {
		return MPEGAudioInfo{}, false
	}
	verBits := (data[1] >> 3) & 0x03
	layerBits := (data[1] >> 1) & 0x03
	brIdx := int((data[2] >> 4) & 0x0F)
	srIdx := int((data[2] >> 2) & 0x03)
	pad := int((data[2] >> 1) & 0x01)
	ver := mpegVersionTable[verBits]
	layer := mpegLayerTable[layerBits]
	if ver == 0 || layer == 0 || srIdx == 3 || brIdx == 0 || brIdx == 15 {
		return MPEGAudioInfo{}, false
	}
	sr := mpegSampleRateTable[ver-1][srIdx]
	if sr == 0 {
		return MPEGAudioInfo{}, false
	}
	br := mpegBitrateKbps(ver, layer, brIdx)
	if br == 0 {
		return MPEGAudioInfo{}, false
	}
	var samples, size int
	switch layer {
	case 1:
		samples = 384
		size = (12*br*1000/sr + pad) * 4
	case 2:
		samples = 1152
		size = 144*br*1000/sr + pad
	default:
		if ver == 1 {
			samples = 1152
			size = 144*br*1000/sr + pad
		} else {
			samples = 576
			size = 72*br*1000/sr + pad
		}
	}
	channels := 2
	if data[3]>>6 == 3 {
		channels = 1
	}
	return MPEGAudioInfo{Channels: channels, FrameSize: size, SampleRate: sr, SamplesPerFrame: samples}, true
}

var (
	mpegVersionTable    = []int{3, 0, 2, 1}
	mpegLayerTable      = []int{0, 3, 2, 1}
	mpegSampleRateTable = [3][4]int{{44100, 48000, 32000, 0}, {22050, 24000, 16000, 0}, {11025, 12000, 8000, 0}}
	mpeg1Bitrate        = [3][16]int{
		{0, 32, 64, 96, 128, 160, 192, 224, 256, 288, 320, 352, 384, 416, 448, 0},
		{0, 32, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 384, 0},
		{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0},
	}
	mpeg2BitrateI = [16]int{0, 32, 48, 56, 64, 80, 96, 112, 128, 144, 160, 176, 192, 224, 256, 0}
	mpeg2Bitrate2 = [16]int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0}
)

// mpegBitrateKbps 查询 MPEG 音频帧的码率值（单位 kbps）。
func mpegBitrateKbps(ver, layer, idx int) int {
	if ver == 1 {
		return mpeg1Bitrate[layer-1][idx]
	}
	if layer == 1 {
		return mpeg2BitrateI[idx]
	}
	return mpeg2Bitrate2[idx]
}
