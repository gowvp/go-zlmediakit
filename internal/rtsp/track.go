package rtsp

import (
	"strconv"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

// 由 SDP 生成轨道时用到的固定值。
const (
	// aacConfigHexLen 是 AAC 的 config= 取用的十六进制字符数（2 字节），不足左补 0，超出截断。
	aacConfigHexLen = 4
	// defaultAudioBit 是没有专门轨道实现的音频编码默认的采样位数。
	defaultAudioBit = 16
	// vpxDefaultFPS 是 VP8、VP9、MPEG2 视频轨在码流里还读不到帧率时对外报告的帧率。
	vpxDefaultFPS = 30
)

// TrackInfo 根据 SDP 段生成轨道，返回它在 getMediaList 里会显示的信息。
// ok 为 false 表示官方版不会为这一段建轨道（编码不认识、AAC 没有 config 等），
// 此时不是错误，该段被忽略；err 不为空表示官方版在建轨道时抛异常（比如 AAC 配置非法），
// 官方的做法是断开这次推流连接。
func (t *SDPTrack) TrackInfo() (info media.TrackInfo, ok bool, err error) {
	codec := media.CodecByName(t.Codec)
	if codec == media.CodecInvalid {
		if p, found := staticPayloads[t.PT]; found {
			codec = p.codec
		}
	}
	info, ok, err = t.build(codec)
	if err != nil || !ok || info.CodecType != t.Type {
		// 段类型和编码类型对不上（视频段里写了音频编码）时，官方的类型转换失败，这一段没有轨道。
		return media.TrackInfo{}, false, err
	}
	return info, true, nil
}

// build 按编码分派：有专门实现的编码走各自的规则，其余的编码按通用音频、视频轨处理。
func (t *SDPTrack) build(codec media.CodecID) (media.TrackInfo, bool, error) {
	switch codec {
	case media.CodecH264:
		sps, pps := h264ParamSets(t.fmtpArgs())
		return media.NewH264Track(sps, pps, nil).Info(), true, nil
	case media.CodecH265:
		vps, sps, pps := h265ParamSets(t.fmtpArgs())
		return media.NewH265Track(vps, sps, pps, nil).Info(), true, nil
	case media.CodecAAC:
		return t.buildAAC()
	case media.CodecG711A, media.CodecG711U:
		g, err := media.NewG711Track(codec, nil)
		if err != nil {
			return media.TrackInfo{}, false, err
		}
		return g.Info(), true, nil
	case media.CodecOpus:
		return media.NewOpusTrack(nil).Info(), true, nil
	case media.CodecInvalid:
		return media.TrackInfo{}, false, nil
	}
	return t.buildGeneric(codec), true, nil
}

// buildAAC 取 fmtp 里的 config= 生成 AAC 轨道。没有 config 时不建轨道。
func (t *SDPTrack) buildAAC() (media.TrackInfo, bool, error) {
	cfg := aacConfigFromFmtp(t.Fmtp)
	if cfg == nil {
		return media.TrackInfo{}, false, nil
	}
	a, err := media.NewAACTrack(cfg, nil)
	if err != nil {
		return media.TrackInfo{}, false, err
	}
	return a.Info(), true, nil
}

// buildGeneric 生成没有专门实现的编码的轨道信息：音频取 SDP 的采样率和声道（0 时用默认值），
// 视频没有宽高、也不就绪。
func (t *SDPTrack) buildGeneric(codec media.CodecID) media.TrackInfo {
	info := media.TrackInfo{CodecID: codec, CodecName: codec.Name(), CodecType: codec.TrackType()}
	switch info.CodecType {
	case media.TrackAudio:
		info.Ready = true
		info.SampleRate = t.SampleRate
		if info.SampleRate == 0 {
			info.SampleRate = clockRateByCodec(codec)
		}
		info.Channels = max(t.Channels, 1)
		info.SampleBit = defaultAudioBit
	case media.TrackVideo:
		if codec == media.CodecVP8 || codec == media.CodecVP9 || codec == media.CodecMP2V {
			info.FPS = vpxDefaultFPS
		}
	}
	return info
}

// clockRateByCodec 按编码在静态负载类型表里查时钟频率，查不到返回 0。
func clockRateByCodec(codec media.CodecID) int {
	for _, p := range staticPayloads {
		if p.codec == codec {
			return p.clockRate
		}
	}
	return 0
}

// fmtpArgs 把 fmtp 按分号拆成键值，键不区分大小写，同名键后出现的覆盖先出现的。
// 键值两端的空白（空格、回车、换行、制表）会被去掉。
func (t *SDPTrack) fmtpArgs() map[string]string {
	args := map[string]string{}
	for _, kv := range strings.Split(t.Fmtp, ";") {
		if kv == "" {
			continue
		}
		k, v, _ := strings.Cut(kv, "=")
		k = strings.ToLower(strings.Trim(k, sdpTrimChars))
		if k != "" || strings.Contains(kv, "=") {
			args[k] = strings.Trim(v, sdpTrimChars)
		}
	}
	return args
}

// h264ParamSets 取 sprop-parameter-sets 里逗号分隔的 SPS、PPS 并解码；
// 没有逗号、解码失败或任一为空时都当作没有参数集，轨道稍后从码流里恢复。
func h264ParamSets(args map[string]string) (sps, pps []byte) {
	s, p, found := strings.Cut(cstr(args["sprop-parameter-sets"]), ",")
	if !found {
		return nil, nil
	}
	sps, pps = decodeBase64(s), decodeBase64(p)
	if len(sps) == 0 || len(pps) == 0 {
		return nil, nil
	}
	return stripStartCode(sps), stripStartCode(pps)
}

// h265ParamSets 取 sprop-vps、sprop-sps、sprop-pps 并解码；SPS 或 PPS 为空时当作没有参数集。
func h265ParamSets(args map[string]string) (vps, sps, pps []byte) {
	vps = decodeBase64(args["sprop-vps"])
	sps = decodeBase64(args["sprop-sps"])
	pps = decodeBase64(args["sprop-pps"])
	if len(sps) == 0 || len(pps) == 0 {
		return nil, nil, nil
	}
	return stripStartCode(vps), stripStartCode(sps), stripStartCode(pps)
}

// stripStartCode 去掉参数集前面的 3 字节或 4 字节起始码，官方按起始码长度记录前缀后再存放。
func stripStartCode(b []byte) []byte {
	switch {
	case len(b) >= 4 && b[0] == 0 && b[1] == 0 && b[2] == 0 && b[3] == 1:
		return b[4:]
	case len(b) >= 3 && b[0] == 0 && b[1] == 0 && b[2] == 1:
		return b[3:]
	}
	return b
}

// aacConfigFromFmtp 取 fmtp 里 "config=" 之后的十六进制串：先取到第一个分号为止，
// 取出来是空串（比如 "config=;sizelength=13"）就改取到结尾的全部内容；仍为空返回 nil。
// 不足 4 位左边补 0，超过 4 位只取前 4 位，再转成 2 字节的 AudioSpecificConfig。
// 某两位不是十六进制时，官方的 sscanf 不写入目标变量，目标变量沿用上一轮（第一轮为 0）的值，
// 官方镜像实测 "12ZZ" 得到 0x12 0x12，这里照此处理。
func aacConfigFromFmtp(fmtp string) []byte {
	_, rest, found := strings.Cut(cstr(fmtp), "config=")
	if !found {
		return nil
	}
	hex, _, _ := strings.Cut(rest, ";")
	if hex == "" {
		hex = rest
	}
	if hex == "" {
		return nil
	}
	hex = strings.Repeat("0", max(0, aacConfigHexLen-len(hex))) + hex
	hex = hex[:aacConfigHexLen]
	cfg := make([]byte, aacConfigHexLen/2)
	var last byte
	for i := range cfg {
		if v, err := strconv.ParseUint(hex[i*2:i*2+2], 16, 8); err == nil {
			last = byte(v)
		}
		cfg[i] = last
	}
	return cfg
}

// decodeBase64 按官方（来自 ffmpeg）的宽松规则解码：遇到 "=" 或结尾停止，
// 出现标准字母表以外的字符（包括换行、空格、URL 安全字符）整体失败返回 nil，不校验补位。
func decodeBase64(s string) []byte {
	s = cstr(s)
	var out []byte
	var v uint32
	for i := 0; i < len(s) && s[i] != '='; i++ {
		d, ok := base64Digit(s[i])
		if !ok {
			return nil
		}
		v = v<<6 + uint32(d)
		if i&3 != 0 {
			out = append(out, byte(v>>(6-2*(i&3))))
		}
	}
	return out
}

// base64Digit 返回标准 base64 字母表中字符对应的 6 位值。
func base64Digit(c byte) (byte, bool) {
	switch {
	case c >= 'A' && c <= 'Z':
		return c - 'A', true
	case c >= 'a' && c <= 'z':
		return c - 'a' + 26, true
	case c >= '0' && c <= '9':
		return c - '0' + 52, true
	case c == '+':
		return 62, true
	case c == '/':
		return 63, true
	}
	return 0, false
}
