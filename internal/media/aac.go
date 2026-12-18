package media

import (
	"errors"
)

// AAC 配置相关常量，数值来自 ISO-14496-3 和官方 media-server 的 mpeg4-aac。
const (
	// ADTSHeaderLen 是不带 CRC 的 ADTS 头长度，和官方 ADTS_HEADER_LEN 一致。
	ADTSHeaderLen = 7
	// aacDumpBufSize 是生成 ADTS 头时的输出缓冲大小，和官方 AACTrack 里 char adts_header[32] 一致；
	// 带 PCE 的头放不下时官方会返回 0 个 PCE 字节，这个行为也要保留。
	aacDumpBufSize = 32
	// aacMakeBufSize 是生成 AudioSpecificConfig 时的缓冲大小，和官方 makeAacConfig 里 char buf[32] 一致。
	aacMakeBufSize = 32
	// aacMaxFrameLen 是 ADTS 头能表示的帧长上限（payload+7 必须小于它），官方 adts_save 的限制。
	aacMaxFrameLen = 1 << 12
	// aacPCEBufSize 是官方 mpeg4_aac_t 里 pce 数组的字节数。
	aacPCEBufSize = 64
	// aacMaxSamplingIndex 是官方断言允许的最大采样率下标。
	aacMaxSamplingIndex = 0xc
	// aacIDPCE 是 ADTS 里程序配置元素的语法元素编号。
	aacIDPCE = 5
)

// aacFrequencies 是采样率下标表。
var aacFrequencies = [...]uint32{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}

// aacChannelCounts 是 channel_configuration 到声道数的对照表。
var aacChannelCounts = [...]uint8{0, 1, 2, 3, 4, 5, 6, 8}

// 公开的 AAC 错误。
var (
	// ErrAACAssert 表示官方版在这个输入上会触发 assert（抛 AssertFailedException，通常导致连接被关闭）。
	ErrAACAssert = errors.New("aac: 官方版在该输入上断言失败")
	// ErrAACConfig 表示配置或 ADTS 头无效（官方版返回空串或负数）。
	ErrAACConfig = errors.New("aac: 配置无效")
)

// aacAssertion 是内部用来模拟 assert 抛异常的 panic 值，只在本文件的公开函数里被 recover。
type aacAssertion struct{}

// aacAssert 条件不成立时抛出 aacAssertion，对应官方 media-server 里的 assert（被 ZLM 改成抛异常）。
func aacAssert(cond bool) {
	if !cond {
		panic(aacAssertion{})
	}
}

// catchAACAssert 把内部的断言 panic 转成 ErrAACAssert，其余 panic 原样抛出。
func catchAACAssert(err *error) {
	if r := recover(); r != nil {
		if _, ok := r.(aacAssertion); !ok {
			panic(r)
		}
		*err = ErrAACAssert
	}
}

// aacFrequencyTo 把采样率下标转成采样率，越界返回 0。
func aacFrequencyTo(index uint8) uint32 {
	if int(index) >= len(aacFrequencies) {
		return 0
	}
	return aacFrequencies[index]
}

// aacChannelCount 把 channel_configuration 转成声道数，越界返回 0。
func aacChannelCount(cc uint8) uint8 {
	if int(cc) >= len(aacChannelCounts) {
		return 0
	}
	return aacChannelCounts[cc]
}

// mpeg4AAC 保存解析出来的 AAC 参数，字段含义和官方 mpeg4_aac_t 一致。
type mpeg4AAC struct {
	profile, samplingIndex, channelConfig uint8
	samplingFrequency, extensionFrequency uint32
	extensionAudioObjectType              uint8
	extensionChannelConfig                uint8
	channels                              uint8
	sbr, ps                               bool
	pce                                   [aacPCEBufSize]byte
	npce                                  int
}

// AACInfo 是从 AudioSpecificConfig 解析出来的参数。
type AACInfo struct {
	SampleRate int
	Channels   int
}

// AACFrameLength 返回 ADTS 帧长（含头）。数据不足 7 字节或同步字不对返回 -1，和官方 getAacFrameLength 一致。
func AACFrameLength(data []byte) int {
	if len(data) < ADTSHeaderLen {
		return -1
	}
	if data[0] != 0xFF || data[1]&0xF0 != 0xF0 {
		return -1
	}
	return int(data[3]&0x03)<<11 | int(data[4])<<3 | int(data[5]>>5)&0x07
}

// MakeAACConfig 从 ADTS 头生成 AudioSpecificConfig。头无效返回 ErrAACConfig（官方返回空串），
// 官方会触发 assert 的输入返回 ErrAACAssert。
func MakeAACConfig(adts []byte) (cfg []byte, err error) {
	defer catchAACAssert(&err)
	var aac mpeg4AAC
	if aacADTSLoad(adts, &aac) > 0 {
		buf := make([]byte, aacMakeBufSize)
		if n := aacASCSave(&aac, buf); n > 0 {
			return buf[:n], nil
		}
	}
	return nil, ErrAACConfig
}

// RegenerateAACConfig 返回官方版各下游封装器（MP4 录制的 esds 等）实际拿到的 AudioSpecificConfig。
// 对照台实测（conformance 的 TestMP4Write_aacConfig）：推流端无论送来 2、3、5、7 字节的配置，录出的总是 2 字节；
// SBR 的显式写法 2b920800 变成 1390（档次 5 变成 2，采样率、声道按核心层）。
// 这正是「配置解析后生成 ADTS 头，再从 ADTS 头生成配置」的往返结果（档次、采样率下标、声道配置三项）。
// 官方源码里没有找到这一步的字面位置（RTMP 解码只是原样 setExtraData），规则以实测为准，放在轨道层是因为所有封装器共用同一份配置。
// 配置解析失败（官方在这种配置下推流会被断开）时返回错误，不修改输入。
func RegenerateAACConfig(cfg []byte) ([]byte, error) {
	adts, err := DumpAACConfig(cfg, 0)
	if err != nil {
		return nil, err
	}
	return MakeAACConfig(adts)
}

// DumpAACConfig 按 AudioSpecificConfig 生成 payloadLen 字节负载对应的 ADTS 头（含 PCE 时头更长）。
// 配置无效或帧太长返回 ErrAACConfig（官方返回负数），官方会触发 assert 的输入返回 ErrAACAssert。
func DumpAACConfig(config []byte, payloadLen int) (adts []byte, err error) {
	defer catchAACAssert(&err)
	if payloadLen < 0 {
		return nil, ErrAACConfig
	}
	var aac mpeg4AAC
	if aacASCLoad(config, &aac) <= 0 {
		return nil, ErrAACConfig
	}
	out := make([]byte, aacDumpBufSize)
	n := aacADTSSave(&aac, payloadLen, out)
	if n <= 0 {
		return nil, ErrAACConfig
	}
	return out[:n], nil
}

// ParseAACConfig 从 AudioSpecificConfig 解析采样率和声道数，规则和官方 parseAacConfig 一致。
func ParseAACConfig(config []byte) (info AACInfo, err error) {
	defer catchAACAssert(&err)
	var aac mpeg4AAC
	if aacASCLoad(config, &aac) <= 0 {
		return AACInfo{}, ErrAACConfig
	}
	return AACInfo{SampleRate: int(aac.samplingFrequency), Channels: int(aac.channels)}, nil
}

// aacADTSLoad 解析 ADTS 头，返回头长度，数据不足返回 -1。channel_configuration 为 0 时继续读 PCE。
func aacADTSLoad(data []byte, aac *mpeg4AAC) int {
	if len(data) < ADTSHeaderLen {
		return -1
	}
	*aac = mpeg4AAC{}
	aacAssert(data[0] == 0xFF && data[1]&0xF0 == 0xF0)
	aac.profile = (data[2]>>6)&0x03 + 1
	aac.samplingIndex = (data[2] >> 2) & 0x0F
	aac.channelConfig = (data[2]&0x01)<<2 | (data[3]>>6)&0x03
	aacAssert(aac.samplingIndex <= aacMaxSamplingIndex)
	aac.channels = aacChannelCount(aac.channelConfig)
	aac.samplingFrequency = aacFrequencyTo(aac.samplingIndex)
	aac.extensionFrequency = aac.samplingFrequency
	if aac.channelConfig == 0 {
		return aacADTSPCELoad(data, aac)
	}
	return ADTSHeaderLen
}

// aacADTSPCELoad 读 ADTS 头后面可能带的程序配置元素（PCE）。返回头总长度，读取出错返回 -1。
func aacADTSPCELoad(data []byte, aac *mpeg4AAC) int {
	offset := ADTSHeaderLen
	if data[1]&0x01 == 0 { // protection_absent 为 0，后面有 CRC 和原始数据块位置
		offset += 2 * int(data[6]&0x03)
		offset += 2
	}
	if len(data) <= offset {
		return offset
	}
	bits := &mbits{data: data[offset:]}
	if bits.readN(3) != aacIDPCE {
		return ADTSHeaderLen
	}
	pce := &mbits{data: aac.pce[:]}
	aac.npce = aacPCELoad(bits, aac, pce)
	if bits.err {
		return -1
	}
	return ADTSHeaderLen + (pce.bits+7)/8
}

// aacADTSSave 按 AAC 参数生成 ADTS 头，payload 是后面负载的字节数。
// 返回头长度；输出缓冲小于 7 字节或帧长不小于 4096 返回 -1。
func aacADTSSave(aac *mpeg4AAC, payload int, data []byte) int {
	length := payload + ADTSHeaderLen
	if len(data) < ADTSHeaderLen || length >= aacMaxFrameLen {
		return -1
	}
	if aac.channelConfig == 0 && aac.npce > 0 {
		length += aacADTSPCESave(data, aac)
	}
	aacAssert(aac.profile > 0 && aac.profile < 31)
	aacAssert(aac.channelConfig <= 7)
	aacAssert(aac.samplingIndex <= aacMaxSamplingIndex)
	data[0] = 0xFF
	data[1] = 0xF0 | 0x01 // 同步字、MPEG-4、layer 0、无 CRC
	data[2] = (aac.profile-1)<<6 | (aac.samplingIndex&0x0F)<<2 | (aac.channelConfig>>2)&0x01
	data[3] = (aac.channelConfig&0x03)<<6 | byte((length>>11)&0x03)
	data[4] = byte(length >> 3)
	data[5] = byte(length&0x07)<<5 | 0x1F
	data[6] = 0xFC
	return length - payload
}

// aacADTSPCESave 把 PCE 写到 ADTS 头后面，返回写入的字节数；缓冲放不下或写入出错返回 0。
func aacADTSPCESave(data []byte, aac *mpeg4AAC) int {
	if aac.npce+ADTSHeaderLen > len(data) {
		return 0
	}
	src := *aac
	pce := &mbits{data: aac.pce[:aac.npce]}
	adts := &mbits{data: data[ADTSHeaderLen:]}
	adts.writeN(aacIDPCE, 3)
	aacPCELoad(pce, &src, adts)
	aacAssert(src.channels == aac.channels && (adts.bits+7)/8 <= len(data))
	if pce.err {
		return 0
	}
	return (adts.bits + 7) / 8
}

// aacASCLoad 解析 AudioSpecificConfig，返回消耗的字节数，不足 2 字节或解析出错返回 -1。
// 前两个字节的取值先过一遍断言（profile 不能是 0 或 31，声道配置不能超过 7，采样率下标不能超过 12），
// 超过 2 字节的配置再按完整语法解析。
func aacASCLoad(data []byte, aac *mpeg4AAC) int {
	if len(data) < 2 {
		return -1
	}
	*aac = mpeg4AAC{}
	aac.profile = (data[0] >> 3) & 0x1F
	aac.samplingIndex = (data[0]&0x07)<<1 | (data[1]>>7)&0x01
	aac.channelConfig = (data[1] >> 3) & 0x0F
	aacAssert(aac.profile > 0 && aac.profile < 31)
	aacAssert(aac.channelConfig <= 7)
	aacAssert(aac.samplingIndex <= aacMaxSamplingIndex)
	aac.channels = aacChannelCount(aac.channelConfig)
	aac.samplingFrequency = aacFrequencyTo(aac.samplingIndex)
	aac.extensionFrequency = aac.samplingFrequency
	if len(data) > 2 {
		bits := &mbits{data: data}
		aacASCLoadFull(bits, aac)
		bits.align(8)
		if bits.err {
			return -1
		}
		return bits.bits / 8
	}
	return 2
}

// aacASCSave 把 AAC 参数写成 AudioSpecificConfig，返回字节数；缓冲不够返回 -1。
// 带 PCE 的配置把 PCE 原样接在后面。
func aacASCSave(aac *mpeg4AAC, data []byte) int {
	if len(data) < 2+aac.npce {
		return -1
	}
	cc := aac.channelConfig
	if aac.npce > 0 {
		cc = 0
	}
	aacAssert(aac.profile > 0 && aac.profile < 31)
	aacAssert(aac.channelConfig <= 7)
	aacAssert(aac.samplingIndex <= aacMaxSamplingIndex)
	data[0] = aac.profile<<3 | (aac.samplingIndex>>1)&0x07
	data[1] = (aac.samplingIndex&0x01)<<7 | (cc&0x0F)<<3
	if aac.channelConfig == 0 && aac.npce > 0 {
		copy(data[2:], aac.pce[:aac.npce])
		return 2 + aac.npce
	}
	return 2
}
