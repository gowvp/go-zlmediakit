package rtmpwire

// 桥接用例用到的另外几种编码的真实样本字节：H.265（64x48，VPS/SPS/PPS 加三帧）、AAC（48000Hz 立体声）和 Opus（48000Hz 单声道）。
// 这些字节由 ffmpeg（libx265、aac、libopus）生成后固定在源码里，服务端要按编码解析它们，所以必须是真实可解码的数据。
const (
	// h265HvccHex 是 H.265 的 HEVCDecoderConfigurationRecord（hvcC），推流端在序列头里发它。
	h265HvccHex = "0101600000009000000000001ef000fcfdf8f800000f03a00001001840010c01ffff01600000030090000003000003001eba0240a10001002742010101600000030090000003000003001ea02083165ba4a4c2f0168080000003008000000c84a2000100064401c073c089"
	// h265VPSHex 是 H.265 的 VPS NAL（含 NAL 头）。
	h265VPSHex = "40010c01ffff01600000030090000003000003001eba0240"
	// h265SPSHex 是 H.265 的 SPS NAL（64x48）。
	h265SPSHex = "42010101600000030090000003000003001ea02083165ba4a4c2f0168080000003008000000c84"
	// h265PPSHex 是 H.265 的 PPS NAL。
	h265PPSHex = "4401c073c089"
	// h265IDRHex 是 H.265 的 IDR_N_LP 帧 NAL（关键帧）。
	h265IDRHex = "2801ac76071c2472d16f"
	// h265PHex 是 H.265 的 TRAIL_R 帧 NAL（非关键帧）。
	h265PHex = "0201d0097883b09e5c"
	// h265CRAHex 是 H.265 的 CRA 帧 NAL（也是关键帧，用来看第二个 GOP）。
	h265CRAHex = "2a01ac08f5148009ad4028fad3c0"
	// aac48CfgHex 是 AAC-LC、48000Hz、立体声的 AudioSpecificConfig。
	aac48CfgHex = "1190"
	// aac48Frame1Hex 是 48000Hz 立体声 AAC 的一帧裸数据。
	aac48Frame1Hex = "214a6cfe1f87e1f84c592bb2c97564bab29d37fbf9d5b6f5739ffe3f7f3ad71abd7edffc7efe75ae357af7ffe9f8f3ad6b5ab1b53b36eb9e798091b4a4f4b5ace54cfcee7fd092d6d4060dd03e942be940fa7d35980fa7d3e9401f4fa7d3581f4fa7d35d06007d3e9f4d666c00451a021b7a64120a279dd75a6239aac4421899f2899f2899f2f9444c1f2f9718983e5f2e24c1f2f97ca288801f2f97cb8c51000950e584fc079c59c0909090909090909090909090939303b60ef83be0ef8dfefe756dad5ce7ff8fdfceb415ffc7efe75a0e3ffa7e3ceb400000000000000038"
	// aac48Frame2Hex 是 48000Hz 立体声 AAC 的另一帧裸数据。
	aac48Frame2Hex = "2178cffffff0009567127502427dbfbfefd5eb8e27522e5cd48e3b92d57ed4036c719a1f7163cf1f3638e38b3213d7248ee06ccd33323befef09fe3e1b1efef08f8f8cc3dfde13e4f86d2ea26cfe1d9346026489e0ea55d79d92a37d57889f6feffbf57ae389d48b9735238ee4b55a00000000000038"
	// opusHeadHex 是 OpusHead（单声道、48000Hz），enhanced RTMP 的 Opus 序列头直接放它。
	opusHeadHex = "4f707573486561640101380180bb0000000000"
	// opusPkt1Hex 是一个 20ms 的 Opus 包。
	opusPkt1Hex = "788201b76c4724ea02466ffab6038c8134d6e85e01eb1bb15eefc97818f20ab32141ccd1a69fe18a9b869d6b81ea049eeb408a2b47502809d0465300744db69f7ac3f400f9"
	// opusPkt2Hex 是下一个 20ms 的 Opus 包。
	opusPkt2Hex = "78a33ff7ac9885035c260a579f8af28d3d6c854cc013ea41b661e777fb7714cc5875af3512c7f70b2105785be14678b2f5e27d8fb578fa6929d3cb"
	// opusPkt3Hex 是再下一个 20ms 的 Opus 包。
	opusPkt3Hex = "789ba312514500ace351982a38b483a856e930749e1ac67b15b61c0a192ae8edc49ad779dd764076eb46a55eddf5e82ba82874b005"
)

// 视频、音频包头里和编码相关的固定字节与 FourCC。
const (
	// h265LegacyKeyHead 和 h265LegacyInterHead 是国内扩展（编码号 12）H.265 关键帧、非关键帧的头字节。
	h265LegacyKeyHead   = 0x1C
	h265LegacyInterHead = 0x2C

	// exVideoKeyBase 和 exVideoInterBase 是 enhanced RTMP 视频头的首字节：最高位 IsExHeader=1，
	// 接着 3 位帧类型（1 关键帧、2 非关键帧），低 4 位是包类型，用的时候或上包类型。
	exVideoKeyBase   = 0x90
	exVideoInterBase = 0xA0

	// 视频包类型：序列头、带合成时间的编码帧、序列结束、不带合成时间的编码帧。
	exPktSeqStart    = 0
	exPktCoded       = 1
	exPktSeqEnd      = 2
	exPktCodedNoCTS  = 3
	exAudioHeadBase  = 0x90 // 音频头：编码号 9（扩展头）放高 4 位，低 4 位是包类型
	fourccHEVC       = "hvc1"
	fourccOpus       = "Opus"
	opusLegacyHead   = 0xDF // 国内扩展 Opus（编码号 13）、44100Hz、16 位、立体声的标志字节
	g711AHead        = 0x72 // G.711 A-law：编码号 7、速率位 0、16 位、单声道
	g711UHead        = 0x82 // G.711 mu-law：编码号 8，其余同上
	g711FrameSamples = 160  // 一帧 G.711 的采样字节数（8000Hz、20ms）
	g711ASilence     = 0xD5 // A-law 的静音字节
	g711USilence     = 0xFF // mu-law 的静音字节
)

// lengthPrefixed 把若干 NAL 拼成“4 字节长度加数据”的形式，这是 FLV 里 H.264/H.265 帧数据的写法。
func lengthPrefixed(nals ...[]byte) []byte {
	var out []byte
	for _, n := range nals {
		out = append(out, byte(len(n)>>24), byte(len(n)>>16), byte(len(n)>>8), byte(len(n)))
		out = append(out, n...)
	}
	return out
}

// cts24 把带符号的合成时间偏移编码成 3 字节大端补码。
func cts24(cts int32) []byte { return []byte{byte(cts >> 16), byte(cts >> 8), byte(cts)} }

// H264Frame 返回一个任意 NAL 组合的 H.264 帧包：key 决定帧类型，cts 是合成时间偏移，nals 按顺序放进去。
func H264Frame(key bool, cts int32, nals ...[]byte) []byte {
	head := byte(videoInterHead)
	if key {
		head = videoKeyHead
	}
	out := append([]byte{head, 1}, cts24(cts)...)
	return append(out, lengthPrefixed(nals...)...)
}

// H264SPS 返回 H.264 样本的 SPS NAL（不含起始码）。
func H264SPS() []byte { return mustHex(spsHex) }

// H264PPS 返回 H.264 样本的 PPS NAL（不含起始码）。
func H264PPS() []byte { return mustHex(ppsHex) }

// H264IDR 返回 H.264 样本的 IDR 帧 NAL（不含起始码）。
func H264IDR() []byte { return mustHex(idrHex) }

// H264P 返回 H.264 样本的非关键帧 NAL（不含起始码）。
func H264P() []byte { return mustHex(pHex) }

// 高档（profile_idc 100）的 H.264 样本：64x48 灰屏，由 ffmpeg 的 libx264 生成。
// 用来看序列头里的 avcC 不带 High 档扩展字节时，服务端重新封装会不会按参数集重新生成。
const (
	h264HighSPSHex = "6764000aacb208f60220000003002000000641e244c9"
	h264HighPPSHex = "68ebc3cb22c0"
	h264HighIDRHex = "6588840bfffef6aefcdc54a970eacbda58dcbdc3bd6941f0c7"
	h264HighPHex   = "419a3b10bffe8dc3"
)

// H264HighConfig 返回 High 档 H.264 的序列头包，avcC 里没有 High 档的扩展字节。
func H264HighConfig() []byte {
	return avcConfigPacket(mustHex(h264HighSPSHex), mustHex(h264HighPPSHex))
}

// H264HighKey 返回 High 档 H.264 样本的关键帧视频包。
func H264HighKey() []byte { return avcNALU(videoKeyHead, mustHex(h264HighIDRHex)) }

// H264HighInter 返回 High 档 H.264 样本的非关键帧视频包。
func H264HighInter() []byte { return avcNALU(videoInterHead, mustHex(h264HighPHex)) }

// H265VPS 返回 H.265 样本的 VPS NAL（不含起始码）。
func H265VPS() []byte { return mustHex(h265VPSHex) }

// H265SPS 返回 H.265 样本的 SPS NAL（不含起始码）。
func H265SPS() []byte { return mustHex(h265SPSHex) }

// H265PPS 返回 H.265 样本的 PPS NAL（不含起始码）。
func H265PPS() []byte { return mustHex(h265PPSHex) }

// H265IDR 返回 H.265 样本的 IDR 帧 NAL（不含起始码）。
func H265IDR() []byte { return mustHex(h265IDRHex) }

// H265P 返回 H.265 样本的非关键帧 NAL（不含起始码）。
func H265P() []byte { return mustHex(h265PHex) }

// H265CRA 返回 H.265 样本的 CRA 帧 NAL（不含起始码），它也是关键帧。
func H265CRA() []byte { return mustHex(h265CRAHex) }

// H265ConfigLegacy 返回国内扩展（编码号 12）的 H.265 序列头包。
func H265ConfigLegacy() []byte {
	return append([]byte{h265LegacyKeyHead, 0, 0, 0, 0}, mustHex(h265HvccHex)...)
}

// H265ConfigEnhanced 返回 enhanced RTMP 的 H.265 序列头包（FourCC hvc1）。
func H265ConfigEnhanced() []byte {
	out := append([]byte{exVideoKeyBase | exPktSeqStart}, fourccHEVC...)
	return append(out, mustHex(h265HvccHex)...)
}

// H265Legacy 返回国内扩展的 H.265 帧包，结构和 H.264 一样，只是编码号是 12。
func H265Legacy(key bool, cts int32, nals ...[]byte) []byte {
	head := byte(h265LegacyInterHead)
	if key {
		head = h265LegacyKeyHead
	}
	out := append([]byte{head, 1}, cts24(cts)...)
	return append(out, lengthPrefixed(nals...)...)
}

// H265Enhanced 返回 enhanced RTMP 的 H.265 帧包（包类型 1，带 3 字节合成时间偏移）。
func H265Enhanced(key bool, cts int32, nals ...[]byte) []byte {
	out := append(exVideoHead(key, exPktCoded), cts24(cts)...)
	return append(out, lengthPrefixed(nals...)...)
}

// H265EnhancedNoCTS 返回 enhanced RTMP 的 H.265 帧包（包类型 3，没有合成时间偏移）。
func H265EnhancedNoCTS(key bool, nals ...[]byte) []byte {
	return append(exVideoHead(key, exPktCodedNoCTS), lengthPrefixed(nals...)...)
}

// H265EnhancedSeqEnd 返回 enhanced RTMP 的 H.265 序列结束包。
func H265EnhancedSeqEnd() []byte { return exVideoHead(true, exPktSeqEnd) }

// exVideoHead 返回 enhanced RTMP 视频头：首字节加 4 字节 FourCC（这里固定 hvc1）。
func exVideoHead(key bool, pkt byte) []byte {
	base := byte(exVideoInterBase)
	if key {
		base = exVideoKeyBase
	}
	return append([]byte{base | pkt}, fourccHEVC...)
}

// AAC48Config 返回 48000Hz 立体声 AAC 的序列头包。
func AAC48Config() []byte { return append([]byte{audioAACHead, 0}, mustHex(aac48CfgHex)...) }

// AAC48Frame 返回 48000Hz 立体声 AAC 的第 n（1 或 2）帧数据包。
func AAC48Frame(n int) []byte {
	if n == 2 {
		return append([]byte{audioAACHead, 1}, mustHex(aac48Frame2Hex)...)
	}
	return append([]byte{audioAACHead, 1}, mustHex(aac48Frame1Hex)...)
}

// OpusConfigEnhanced 返回 enhanced RTMP 的 Opus 序列头包：头字节、FourCC 和 OpusHead。
func OpusConfigEnhanced() []byte {
	out := append([]byte{exAudioHeadBase | exPktSeqStart}, fourccOpus...)
	return append(out, mustHex(opusHeadHex)...)
}

// opusPacket 返回第 n（1～3）个样本 Opus 包。
func opusPacket(n int) []byte {
	switch n {
	case 2:
		return mustHex(opusPkt2Hex)
	case 3:
		return mustHex(opusPkt3Hex)
	}
	return mustHex(opusPkt1Hex)
}

// OpusFrameEnhanced 返回 enhanced RTMP 的 Opus 编码帧包（包类型 1）。
func OpusFrameEnhanced(n int) []byte {
	out := append([]byte{exAudioHeadBase | exPktCoded}, fourccOpus...)
	return append(out, opusPacket(n)...)
}

// OpusFrameLegacy 返回国内扩展（编码号 13）的 Opus 帧包：一个标志字节加 Opus 包。
func OpusFrameLegacy(n int) []byte { return append([]byte{opusLegacyHead}, opusPacket(n)...) }

// G711Frame 返回一帧 G.711 音频包：aLaw 为真是 A-law，否则是 mu-law；负载是 20ms 的静音采样。
func G711Frame(aLaw bool) []byte {
	head, silence := byte(g711UHead), byte(g711USilence)
	if aLaw {
		head, silence = g711AHead, g711ASilence
	}
	out := []byte{head}
	for range g711FrameSamples {
		out = append(out, silence)
	}
	return out
}

// MetadataFor 返回推流时发送的元数据对象：pairs 由调用方决定带哪些字段。
func MetadataFor(pairs ...Pair) []byte { return Obj(pairs...) }
