package rtmpmedia

import (
	"math"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/version"
)

const metaTitleKey = "title"

// defaultTitle 返回官方版补进元数据的标题前缀（含服务名）。
func defaultTitle() string { return "Streamed by " + version.ServerName() }

// withTitle 复制元数据并补上 title 字段；不是对象或 ECMA 数组时返回错误（与协议层一致）。
func withTitle(meta any) (any, error) {
	switch m := meta.(type) {
	case rtmp.Object:
		out := rtmp.Object{}
		for k, v := range m {
			out[k] = v
		}
		if _, ok := out[metaTitleKey]; !ok {
			out[metaTitleKey] = defaultTitle()
		}
		return out, nil
	case rtmp.ECMAArray:
		out := rtmp.ECMAArray{}
		for k, v := range m {
			out[k] = v
		}
		if _, ok := out[metaTitleKey]; !ok {
			out[metaTitleKey] = defaultTitle()
		}
		return out, nil
	}
	return nil, errNotObject
}

// codecAMFValue 返回写入 onMetaData 的 videocodecid/audiocodecid，受 enhanced 开关影响。
func codecAMFValue(codec media.CodecID, enhanced bool) any {
	switch codec {
	case media.CodecAV1, media.CodecVP8, media.CodecVP9:
		id, fourcc := vpxCodecs(codec)
		if enhanced {
			return float64(fourcc)
		}
		return float64(id)
	case media.CodecMP3:
		return float64(rtmpCodecMP3)
	case media.CodecH264:
		if enhanced {
			return float64(0x61766331) // avc1
		}
		return float64(rtmpCodecH264)
	case media.CodecH265:
		if enhanced {
			return float64(fourccHEVC)
		}
		return float64(rtmpCodecH265)
	case media.CodecAAC:
		return float64(rtmpCodecAAC)
	case media.CodecG711A:
		return float64(rtmpCodecG711A)
	case media.CodecG711U:
		return float64(rtmpCodecG711U)
	case media.CodecOpus:
		if enhanced {
			return float64(fourccOpus)
		}
		return float64(rtmpCodecOpus)
	default:
		return nil
	}
}

// addTrackToMeta 把轨道参数合并进元数据对象，字段与官方 Metadata::addTrack/VideoMeta/AudioMeta 一致。
func addTrackToMeta(meta map[string]any, t media.Track, enhanced bool) {
	info := t.Info()
	cv := codecAMFValue(t.Codec(), enhanced)
	if cv == nil {
		return
	}
	switch t.Codec().TrackType() {
	case media.TrackVideo:
		if br := trackBitRate(t); br != 0 {
			meta["videodatarate"] = float64(br >> bitRateShift)
		}
		if info.Width > 0 {
			meta["width"] = float64(info.Width)
		}
		if info.Height > 0 {
			meta["height"] = float64(info.Height)
		}
		if v, ok := t.(vpxTrack); ok {
			info.FPS = v.FrameRate()
		}
		if info.FPS > 0 {
			meta["framerate"] = float64(info.FPS)
		}
		meta["videocodecid"] = cv
	case media.TrackAudio:
		if br := trackBitRate(t); br != 0 {
			meta["audiodatarate"] = float64(br >> bitRateShift)
		}
		if info.SampleRate > 0 {
			meta["audiosamplerate"] = float64(info.SampleRate)
		}
		if info.SampleBit > 0 {
			meta["audiosamplesize"] = float64(info.SampleBit)
		}
		if info.Channels > 0 {
			meta["stereo"] = info.Channels > 1
		}
		meta["audiocodecid"] = cv
	}
}

// loadMetaFromAMF 从推流端 onMetaData 解析轨道声明，返回是否有效；无效时调用方需稍后按轨道重建元数据。
func loadMetaFromAMF(val any) (meta map[string]any, ok bool) {
	obj, err := amfObject(val)
	if err != nil {
		return nil, false
	}
	out := map[string]any{}
	for k, v := range obj {
		out[k] = v
	}
	var hasTrack bool
	if v, exists := out["videocodecid"]; exists && !amfEmpty(v) {
		hasTrack = true
	}
	if v, exists := out["audiocodecid"]; exists && !amfEmpty(v) {
		hasTrack = true
	}
	return out, hasTrack
}

// amfObject 把 AMF 值收成 map；ECMA 数组和对象都接受。
func amfObject(val any) (map[string]any, error) {
	switch m := val.(type) {
	case rtmp.Object:
		return map[string]any(m), nil
	case rtmp.ECMAArray:
		return map[string]any(m), nil
	default:
		return nil, errNotObject
	}
}

// amfEmpty 判断 codec id 字段是否相当于未设置。
func amfEmpty(v any) bool {
	switch x := v.(type) {
	case float64:
		return x == 0
	case string:
		return x == ""
	default:
		return v == nil
	}
}

// videoCodecFromMeta 从 videocodecid 字段解析内部编码类型。
func videoCodecFromMeta(v any) media.CodecID {
	switch x := v.(type) {
	case float64:
		id := uint32(x)
		switch id {
		case rtmpCodecH264, 0x61766331:
			return media.CodecH264
		case rtmpCodecVP8, fourccVP8:
			return media.CodecVP8
		case rtmpCodecVP9, fourccVP9:
			return media.CodecVP9
		case rtmpCodecAV1, fourccAV1:
			return media.CodecAV1
		case rtmpCodecH265, fourccHEVC:
			return media.CodecH265
		}
	case string:
		if x == "vp08" {
			return media.CodecVP8
		}
		if x == "vp09" {
			return media.CodecVP9
		}
		if x == "av01" {
			return media.CodecAV1
		}
		if x == "hvc1" || x == "hvcC" {
			return media.CodecH265
		}
		if x == "avc1" {
			return media.CodecH264
		}
	}
	return media.CodecInvalid
}

// audioCodecFromMeta 从 audiocodecid 字段解析内部编码类型。
func audioCodecFromMeta(v any) media.CodecID {
	switch x := v.(type) {
	case float64:
		id := int(x)
		switch id {
		case rtmpCodecMP3, fourccMP3:
			return media.CodecMP3
		case rtmpCodecAAC:
			return media.CodecAAC
		case rtmpCodecG711A:
			return media.CodecG711A
		case rtmpCodecG711U:
			return media.CodecG711U
		case rtmpCodecOpus, fourccOpus:
			return media.CodecOpus
		}
	}
	return media.CodecInvalid
}

// amfInt 从 AMF 值取整数，取不到返回 0。
func amfInt(v any) int {
	switch x := v.(type) {
	case float64:
		if !math.IsNaN(x) && !math.IsInf(x, 0) {
			return int(x)
		}
	case int:
		return x
	case int64:
		return int(x)
	case bool:
		if x {
			return 1
		}
	}
	return 0
}

// 码率换算：元数据里的 videodatarate、audiodatarate 单位是 kbit/s，轨道里存 bit/s（乘 1024，官方就是这么换的）。
const (
	// bitRateShift 是 bit/s 换成元数据里 kbit/s 要右移的位数，对应官方的 `>> 10`。
	bitRateShift = 10
	// maxMetaBitRateKbps 是元数据码率字段的上限：乘 1024 后仍在 int32 范围内（官方用 int 存码率），超出的按上限算。
	maxMetaBitRateKbps = math.MaxInt32 >> bitRateShift
)

// metaBitRate 把元数据里的码率字段（kbit/s）换成 bit/s；缺失、不是数字、负数都按 0（没声明）处理。
func metaBitRate(v any) int {
	return min(max(amfInt(v), 0), maxMetaBitRateKbps) << bitRateShift
}

// setTrackBitRate 给轨道记下推流端声明的码率；轨道不支持码率时什么也不做，bps 为 0 也不用写。
func setTrackBitRate(t media.Track, bps int) {
	if bt, ok := t.(media.BitRateTrack); ok && bps != 0 {
		bt.SetBitRate(bps)
	}
}

// trackBitRate 返回轨道上记的码率（bit/s），轨道不支持码率或没声明时为 0。
func trackBitRate(t media.Track) int {
	if bt, ok := t.(media.BitRateTrack); ok {
		return bt.BitRate()
	}
	return 0
}

// amfBool 从 stereo 字段读是否立体声。
func amfBool(v any) bool {
	b, ok := v.(bool)
	return ok && b
}
