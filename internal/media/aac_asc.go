package media

// mbits 是 AudioSpecificConfig、PCE 用的按位读写器，读写越界的规则和官方 mpeg4_bits 一致：
// 越界时置 err、不推进位置、读取返回 0；之后的读写仍然各自判断是否越界。
// 官方在 n 不在 1 到 64 之间时会触发 assert，这里的调用点位数都是固定值，不会出现。
type mbits struct {
	data []byte
	bits int
	err  bool
}

// readN 读 n 位（n 不超过 32），越界返回 0 并置 err。
func (b *mbits) readN(n int) uint64 {
	if b.bits+n > len(b.data)*8 {
		b.err = true
		return 0
	}
	var v uint64
	for range n {
		v = v<<1 | uint64(b.data[b.bits/8]>>(7-b.bits%8))&1
		b.bits++
	}
	return v
}

// read1 读 1 位。
func (b *mbits) read1() uint64 {
	return b.readN(1)
}

// writeN 写 n 位（高位在前），超出缓冲时置 err 并且不写任何位。
func (b *mbits) writeN(v uint64, n int) {
	if b.bits+n > len(b.data)*8 {
		b.err = true
		return
	}
	for i := n - 1; i >= 0; i-- {
		if v>>i&1 != 0 {
			b.data[b.bits/8] |= 0x80 >> (b.bits % 8)
		}
		b.bits++
	}
}

// align 把位置向上对齐到 n 位的整数倍。
func (b *mbits) align(n int) {
	b.bits = (b.bits + n - 1) / n * n
}

// remain 返回剩余位数；出错后一律为 0。
func (b *mbits) remain() int {
	if b.err {
		return 0
	}
	return len(b.data)*8 - b.bits
}

// copyBits 从 src 读 n 位并原样写到 dst，返回读到的值。读失败时读到 0，照样写 0，和官方 mpeg4_bits_copy 一致。
func copyBits(dst, src *mbits, n int) uint64 {
	v := src.readN(n)
	dst.writeN(v, n)
	return v
}

// 音频对象类型里用到的编号。
const (
	aotSBR = 5
	aotPS  = 29
	aotER  = 22
)

// aacObjectType 读 audioObjectType：5 位，等于 31 时再读 6 位并加 32。
func aacObjectType(b *mbits) uint8 {
	t := uint8(b.readN(5))
	if t == 31 {
		t = 32 + uint8(b.readN(6))
	}
	return t
}

// aacSamplingIndex 读 samplingFrequencyIndex：4 位，等于 15 时后面还有 24 位显式采样率（读出来丢弃，和官方一致）。
func aacSamplingIndex(b *mbits) uint8 {
	idx := uint8(b.readN(4))
	if idx == 0x0F {
		b.readN(24)
	}
	return idx
}

// aacASCLoadFull 按完整语法解析 AudioSpecificConfig（含 SBR、PS 扩展和 PCE），
// 规则和官方 mpeg4_aac_audio_specific_config_load3 一致；官方 assert 的位置都用 aacAssert 保留。
func aacASCLoadFull(b *mbits, aac *mpeg4AAC) {
	aac.profile = aacObjectType(b)
	aac.samplingIndex = aacSamplingIndex(b)
	aac.channelConfig = uint8(b.readN(4))
	aac.channels = aacChannelCount(aac.channelConfig)
	aac.samplingFrequency = aacFrequencyTo(aac.samplingIndex)
	aac.extensionFrequency = aac.samplingFrequency
	aac.extensionChannelConfig = aac.channelConfig
	if aac.profile == aotSBR || aac.profile == aotPS {
		aac.extensionAudioObjectType = aotSBR
		aac.sbr = true
		aac.ps = aac.profile == aotPS
		aac.extensionFrequency = aacFrequencyTo(aacSamplingIndex(b))
		aac.profile = aacObjectType(b)
		if aac.profile == aotER {
			aac.extensionChannelConfig = uint8(b.readN(4))
		}
	} else {
		aac.extensionAudioObjectType = 0
	}
	aacSpecificConfigLoad(b, aac)
	aacErrorProtectionLoad(b, aac)
	aacSyncExtensionLoad(b, aac)
}

// aacSpecificConfigLoad 按 profile 选择具体的 SpecificConfig 解析，不认识的 profile 触发 assert。
func aacSpecificConfigLoad(b *mbits, aac *mpeg4AAC) {
	switch aac.profile {
	case 1, 2, 3, 4, 6, 7, 17, 19, 20, 21, 22, 23:
		aacGASpecificConfigLoad(b, aac)
	case 8:
		aacCELPSpecificConfigLoad(b)
	case 30:
		b.read1() // sacPayloadEmbedding
	default:
		aacAssert(false)
	}
}

// aacErrorProtectionLoad 读错误保护配置的 epConfig，值为 2 或 3 官方没有实现，触发 assert。
func aacErrorProtectionLoad(b *mbits, aac *mpeg4AAC) {
	switch aac.profile {
	case 17, 19, 20, 21, 22, 23, 24, 25, 26, 27, 39:
		ep := b.readN(2)
		aacAssert(ep != 2 && ep != 3)
	}
}

// aacSyncExtensionLoad 读隐式的 SBR、PS 扩展：0x2b7 同步字后面是扩展对象类型，0x548 同步字表示 PS。
func aacSyncExtensionLoad(b *mbits, aac *mpeg4AAC) {
	if aac.extensionAudioObjectType == aotSBR || b.remain() < 16 {
		return
	}
	if b.readN(11) != 0x2b7 {
		return
	}
	aac.extensionAudioObjectType = aacObjectType(b)
	if aac.extensionAudioObjectType == aotSBR {
		aac.sbr = b.read1() != 0
		if aac.sbr {
			aac.extensionFrequency = aacFrequencyTo(aacSamplingIndex(b))
			if b.remain() >= 12 && b.readN(11) == 0x548 {
				aac.ps = b.read1() != 0
			}
		}
	}
	if aac.extensionAudioObjectType == aotER {
		aac.sbr = b.read1() != 0
		if aac.sbr {
			aac.extensionFrequency = aacFrequencyTo(aacSamplingIndex(b))
		}
		aac.extensionChannelConfig = uint8(b.readN(4))
	}
}

// aacGASpecificConfigLoad 解析 GASpecificConfig；channelConfiguration 为 0 时后面跟 PCE。
func aacGASpecificConfigLoad(b *mbits, aac *mpeg4AAC) {
	b.read1() // frameLengthFlag
	if b.read1() != 0 {
		b.readN(14) // coreCoderDelay
	}
	extensionFlag := b.read1() != 0
	if aac.channelConfig == 0 {
		pce := &mbits{data: aac.pce[:]}
		aac.npce = aacPCELoad(b, aac, pce)
	}
	if aac.profile == 6 || aac.profile == 20 {
		b.readN(3) // layerNr
	}
	if !extensionFlag {
		return
	}
	if aac.profile == 22 {
		b.readN(5)  // numOfSubFrame
		b.readN(11) // layer_length
	}
	switch aac.profile {
	case 17, 19, 20, 23:
		b.readN(3) // 三个 resilience 标志
	}
	aacAssert(b.read1() == 0) // extensionFlag3 官方没有实现
}

// aacCELPSpecificConfigLoad 解析 CelpSpecificConfig，只为推进读取位置。
func aacCELPSpecificConfigLoad(b *mbits) {
	if b.read1() == 0 { // isBaseLayer
		if b.read1() != 0 { // isBWSLayer
			b.readN(2)
		} else {
			b.readN(2)
		}
		return
	}
	excitation := b.read1()
	b.read1() // SampleRateMode
	b.read1() // FineRateControl
	switch excitation {
	case 1:
		b.readN(3) // RPE_Configuration
	case 0:
		b.readN(5) // MPE_Configuration
		b.readN(2) // NumEnhLayers
		b.read1()  // BandwidthScalabilityMode
	}
}

// aacPCELoad 解析程序配置元素（PCE），把读到的每一位原样抄到 pce，并累计声道数。
// 返回 PCE 占用的字节数。解析结束后官方会断言 PCE 里的 profile、采样率下标和外层一致。
// 允许超长：字段按上游 PCE 的读取顺序逐个排开，拆成小函数会打乱和上游一一对应的阅读顺序。
func aacPCELoad(b *mbits, aac *mpeg4AAC, pce *mbits) int {
	aac.channels = 0
	copyBits(pce, b, 4) // element_instance_tag
	objectType := copyBits(pce, b, 2)
	samplingIndex := copyBits(pce, b, 4)
	front := copyBits(pce, b, 4)
	side := copyBits(pce, b, 4)
	back := copyBits(pce, b, 4)
	lfe := copyBits(pce, b, 2)
	assoc := copyBits(pce, b, 3)
	cc := copyBits(pce, b, 4)
	if copyBits(pce, b, 1) != 0 {
		copyBits(pce, b, 4) // mono mixdown
	}
	if copyBits(pce, b, 1) != 0 {
		copyBits(pce, b, 4) // stereo mixdown
	}
	if copyBits(pce, b, 1) != 0 {
		copyBits(pce, b, 3) // matrix mixdown、pseudo surround
	}
	for _, n := range [3]uint64{front, side, back} {
		for range n {
			cpe := copyBits(pce, b, 1)
			copyBits(pce, b, 4)
			aac.channels += channelsOfElement(cpe != 0 || aac.ps)
		}
	}
	for range lfe {
		copyBits(pce, b, 4)
		aac.channels++
	}
	for range assoc {
		copyBits(pce, b, 4)
	}
	for range cc {
		copyBits(pce, b, 1)
		copyBits(pce, b, 4)
	}
	b.align(8)
	pce.align(8)
	comment := copyBits(pce, b, 8)
	for range comment {
		copyBits(pce, b, 8)
	}
	aacAssert(uint64(aac.samplingIndex) == samplingIndex)
	aacAssert(uint64(aac.profile) == objectType+1)
	return (pce.bits + 7) / 8
}

// channelsOfElement 返回一个声道元素的声道数：声道对（或 PS）是 2，单声道是 1。
func channelsOfElement(pair bool) uint8 {
	if pair {
		return 2
	}
	return 1
}
