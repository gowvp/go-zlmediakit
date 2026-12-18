package rtmpwire

import "encoding/hex"

// 用例里推流用的真实媒体字节：H.264 的参数集和两帧（64x48 灰屏，baseline）、AAC 的一帧（44100Hz 单声道）。
// 服务端会按编码解析它们，所以必须是真实可解码的数据，而不是随便凑的字节。
const (
	spsHex  = "6742c00ad9047b011000000300100000030320f1226480"
	ppsHex  = "68cb83cb20"
	idrHex  = "6588840bf26280019939393aebaebaebaebc"
	pHex    = "419a3817e360"
	aacHex  = "dc004c61766336332e312e313032000260a55490da7232f3c7a79e355e72e5aaeb244794922fcc241b7703f05eabd8bbee1b2da9691fe3d2f37bdeafc9e06d4c55636cd69af3eb25269aaa62b98aa32694b252c969a5268c9429464a325126b43686d0c0c6cd830322440c6cd9b368912294d9b3714514514514514514514514488a28a28a2891111112111451114512228a228a28a2e0"
	aacCfgH = "1208"
)

// 视频、音频包的头部字节。
const (
	// videoKeyHead 是 H.264 关键帧的头：帧类型 1（关键帧）加编码 7（AVC）。
	videoKeyHead = 0x17

	// videoInterHead 是 H.264 非关键帧的头：帧类型 2 加编码 7。
	videoInterHead = 0x27

	// audioAACHead 是 AAC 音频包的头：编码 10、44100Hz、16 位、立体声标志位。
	audioAACHead = 0xAF
)

// mustHex 把写死的十六进制文本还原成字节；文本是源码里的常量，写错就是程序错误，直接 panic。
func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic("rtmpwire: 非法的内置十六进制常量: " + err.Error())
	}
	return b
}

// Metadata 返回推流时发送的元数据对象：宽高、帧率和编码 ID，用来让服务端登记视频和音频。
func Metadata() []byte {
	return Obj(
		P("duration", Num(0)), P("width", Num(64)), P("height", Num(48)),
		P("videocodecid", Num(7)), P("framerate", Num(25)),
		P("audiocodecid", Num(10)), P("audiosamplerate", Num(44100)),
		P("audiosamplesize", Num(16)), P("stereo", Bool(false)),
	)
}

// H264Config 返回 AVC 序列头视频包（avcC：版本、profile、级别、SPS 和 PPS）。
func H264Config() []byte { return avcConfigPacket(mustHex(spsHex), mustHex(ppsHex)) }

// avcConfigPacket 把一组 SPS、PPS 包成 AVC 序列头视频包：avcC 里只有版本、profile、级别、SPS 和 PPS，不带 High 档的扩展字节。
func avcConfigPacket(sps, pps []byte) []byte {
	out := []byte{videoKeyHead, 0, 0, 0, 0, 1, sps[1], sps[2], sps[3], 0xFF, 0xE1, byte(len(sps) >> 8), byte(len(sps))}
	out = append(out, sps...)
	out = append(out, 1, byte(len(pps)>>8), byte(len(pps)))
	return append(out, pps...)
}

// avcNALU 把一个 NAL 包成 AVC 视频包：头字节、AVCPacketType 1、合成时间 0 和 4 字节长度前缀。
func avcNALU(head byte, nal []byte) []byte {
	out := []byte{head, 1, 0, 0, 0, 0, 0, 0, byte(len(nal))}
	return append(out, nal...)
}

// H264Key 返回一个 H.264 关键帧视频包。
func H264Key() []byte { return avcNALU(videoKeyHead, mustHex(idrHex)) }

// H264Inter 返回一个 H.264 非关键帧视频包。
func H264Inter() []byte { return avcNALU(videoInterHead, mustHex(pHex)) }

// AACConfig 返回 AAC 序列头音频包（AudioSpecificConfig：LC、44100Hz、单声道）。
func AACConfig() []byte { return append([]byte{audioAACHead, 0}, mustHex(aacCfgH)...) }

// AACFrame 返回一帧 AAC 裸数据音频包。
func AACFrame() []byte { return append([]byte{audioAACHead, 1}, mustHex(aacHex)...) }
