package rtmpwire

// 视频样片取自 ffmpeg 的 color=c=blue:size=64x48:rate=25，分别用 libaom-av1、libvpx、
// libvpx-vp9 编两帧 IVF，去掉容器头和各帧头。直接用真实码流，避免用被测编码器生成期望。
const (
	av1KeyHex   = "12000a0a00000002aff79f5f3008321510009000000200000000ebc699d46601d199da83d0"
	av1InterHex = "120032123003c080000006c000000280000080009910"
	vp8KeyHex   = "5003009d012a4000300000470885858885848802020275aa03f8020708d567998f37d200feff4d12fffc5857f1615fc5857ff1615ffcfcceedc5fce600"
	vp8InterHex = "d101000510ac00180018582ff400088c0000"
	vp9KeyHex   = "824983420003f002f60038241c184a00003060000013bffffbfd380011fffffffab1d67ffffffe418800"
	vp9InterHex = "860040929c00500000032000005470"
	// MP3 取自 libmp3lame 的 44100 Hz 单声道 32 kbps 静音首帧，不带 ID3 和 Xing。
	mp3Hex = "fffb10c40003c00001a400000020000034800000044c414d45342e3055555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555555"
)

// VPxSample 按 FourCC 返回独立的关键帧和帧间帧，供桥接脚本和轨道测试共用。
func VPxSample(fourcc string) ([]byte, []byte) {
	switch fourcc {
	case "av01":
		return mustHex(av1KeyHex), mustHex(av1InterHex)
	case "vp08":
		return mustHex(vp8KeyHex), mustHex(vp8InterHex)
	case "vp09":
		return mustHex(vp9KeyHex), mustHex(vp9InterHex)
	default:
		panic("找不到视频样片 " + fourcc)
	}
}

// MP3Sample 返回不带 FLV 头的 MP3 音频帧，方便测试不同的封装方式。
func MP3Sample() []byte { return mustHex(mp3Hex) }
