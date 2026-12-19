package scenarios

import (
	"strconv"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// 桥接用例的固定取值。
const (
	// bridgeDataCSID、bridgeAudioCSID、bridgeVideoCSID 是推流脚本里数据、音频、视频消息用的块流 ID，和 pushMedia 一致。
	bridgeDataCSID  = 4
	bridgeAudioCSID = 6
	bridgeVideoCSID = 7

	// bridgeStreamBase 是桥接用例的流名前缀，后面接用例序号，避免用例之间互相干扰。
	bridgeStreamBase = streamNameBase + "br"
)

// 各编码在元数据里的 codec id：传统编号和 enhanced RTMP 的 FourCC 数值（FourCC 的四个字节按大端拼成整数）。
const (
	codecIDH264     = 7
	codecIDH265     = 12
	codecIDAAC      = 10
	codecIDG711A    = 7
	codecIDG711U    = 8
	codecIDOpus     = 13
	fourccIDHEVC    = 0x68766331 // "hvc1"
	fourccIDOpusNum = 0x4F707573 // "Opus"
)

// bridgeMsg 是推流脚本里的一条消息：类型、时间戳和消息体。
type bridgeMsg struct {
	typ     uint8
	ts      uint32
	payload []byte
}

// vmsg 返回一条视频消息。
func vmsg(ts uint32, p []byte) bridgeMsg { return bridgeMsg{typ: w.TypeVideo, ts: ts, payload: p} }

// amsg 返回一条音频消息。
func amsg(ts uint32, p []byte) bridgeMsg { return bridgeMsg{typ: w.TypeAudio, ts: ts, payload: p} }

// dmsg 返回一条 @setDataFrame 元数据消息（ffmpeg、OBS 等推流端的写法）。
func dmsg(meta []byte) bridgeMsg {
	return bridgeMsg{typ: w.TypeData, payload: w.SetDataFrame(meta)}
}

// plainMeta 返回一条不带 @setDataFrame 的 onMetaData 数据消息（部分推流端的写法）。
func plainMeta(meta []byte) bridgeMsg {
	return bridgeMsg{typ: w.TypeData, payload: w.Cat(w.Str("onMetaData"), meta)}
}

// csidOf 返回一类消息在推流脚本里使用的块流 ID。
func csidOf(typ uint8) uint32 {
	switch typ {
	case w.TypeAudio:
		return bridgeAudioCSID
	case w.TypeVideo:
		return bridgeVideoCSID
	}
	return bridgeDataCSID
}

// sendScript 把脚本按顺序发出去，再等服务端处理完，结果记成名为 phase 的阶段。
func sendScript(s *w.Session, phase string, msgs []bridgeMsg) {
	for _, m := range msgs {
		s.Send(w.Msg{Type: m.typ, Stream: w.MediaStream, Timestamp: m.ts, Payload: m.payload}, csidOf(m.typ))
	}
	s.Drain(phase, w.Quiet(settleQuiet))
}

// bridgeCase 是一个桥接用例：推流端先发 pre，播放器挂上去，推流端再发 live。
// once 为真时播放器只尝试一次（用在“这路流永远不会登记”的用例里，免得白等重试超时）。
type bridgeCase struct {
	name string
	pre  []bridgeMsg
	live []bridgeMsg
	once bool
}

// toCase 把桥接用例包成多连接用例：推流端和播放器各自的会话都记进金样。
func (b bridgeCase) toCase(idx int) rtmpCase {
	return multi("BR/"+b.name, func(e *w.Env) (roles, error) {
		stream := bridgeStreamBase + strconv.Itoa(idx)
		pub, err := startPublisher(e, stream)
		if err != nil {
			return nil, err
		}
		sendScript(pub, "media", b.pre)
		var player *w.Session
		if b.once {
			player, err = startPlayer(e, stream)
		} else {
			player, err = playUntilFound(e, stream)
		}
		if err != nil {
			return nil, err
		}
		if len(b.live) > 0 {
			sendScript(pub, "more", b.live)
		}
		player.Drain("live", w.Quiet(settleQuiet))
		return roles{"publisher": pub, "player": player}, nil
	})
}

// bridgeCases 把脚本清单变成用例，序号决定流名。
func bridgeCases() []rtmpCase { return casesOf(bridgeScripts()) }

// casesOf 把一组桥接脚本依次包成用例，序号决定流名。
func casesOf(scripts []bridgeCase) []rtmpCase {
	var out []rtmpCase
	for i, b := range scripts {
		out = append(out, b.toCase(i))
	}
	return out
}

// metaH264AAC 是 H.264 加 AAC（44100Hz 单声道）的元数据。
func metaH264AAC() []byte { return w.Metadata() }

// metaOf 按给定的视频和音频字段拼元数据对象；视频、音频的 codec id 为 0 表示这一路不写。
func metaOf(videoID, audioID float64, extra ...w.Pair) []byte {
	pairs := []w.Pair{w.P("duration", w.Num(0))}
	if videoID != 0 {
		pairs = append(pairs, w.P("width", w.Num(64)), w.P("height", w.Num(48)),
			w.P("videocodecid", w.Num(videoID)), w.P("framerate", w.Num(25)))
	}
	if audioID != 0 {
		pairs = append(pairs, w.P("audiocodecid", w.Num(audioID)), w.P("audiosamplerate", w.Num(44100)),
			w.P("audiosamplesize", w.Num(16)), w.P("stereo", w.Bool(false)))
	}
	return w.Obj(append(pairs, extra...)...)
}

// h264Basic 是 H.264 加 AAC 的基本脚本：序列头、两个 GOP，播放器挂上去时只应该看到最近的 GOP。
func h264Basic() []bridgeMsg {
	return []bridgeMsg{
		dmsg(metaH264AAC()),
		vmsg(0, w.H264Config()), amsg(0, w.AACConfig()),
		vmsg(0, w.H264Key()), amsg(0, w.AACFrame()),
		vmsg(40, w.H264Inter()), amsg(23, w.AACFrame()),
		vmsg(80, w.H264Inter()), amsg(46, w.AACFrame()),
		vmsg(120, w.H264Key()), amsg(69, w.AACFrame()),
		vmsg(160, w.H264Inter()), amsg(92, w.AACFrame()),
	}
}

// h265Script 返回 H.265 加 AAC 的脚本：config 是序列头包，frame 按位置生成各帧包。
func h265Script(meta []byte, config []byte, frame func(key bool, nals ...[]byte) []byte) []bridgeMsg {
	return []bridgeMsg{
		dmsg(meta), vmsg(0, config), amsg(0, w.AACConfig()),
		vmsg(0, frame(true, w.H265IDR())), amsg(0, w.AACFrame()),
		vmsg(40, frame(false, w.H265P())), amsg(23, w.AACFrame()),
		vmsg(80, frame(true, w.H265CRA())), amsg(46, w.AACFrame()),
		vmsg(120, frame(false, w.H265P())),
	}
}

// opusScript 返回 H.264 加 Opus 的脚本：meta 是元数据，cfg 是 Opus 序列头（国内扩展没有），frame 返回第 n 个 Opus 帧包。
func opusScript(meta, cfg []byte, frame func(n int) []byte) []bridgeMsg {
	out := []bridgeMsg{dmsg(meta), vmsg(0, w.H264Config())}
	if cfg != nil {
		out = append(out, amsg(0, cfg))
	}
	return append(out,
		vmsg(0, w.H264Key()), amsg(0, frame(1)),
		vmsg(40, w.H264Inter()), amsg(20, frame(2)),
		vmsg(80, w.H264Inter()), amsg(40, frame(3)),
	)
}

// bridgeScripts 是全部桥接用例的脚本清单：每一项是一个独立的用例，没有共用逻辑，所以放在一个函数里。
// 允许超长：这是用例清单，拆开只会让同类用例分散。
func bridgeScripts() []bridgeCase {
	sps, pps, idr, p := w.H264SPS(), w.H264PPS(), w.H264IDR(), w.H264P()
	sei := []byte{0x06, 0x05, 0x02, 0xAB, 0xCD, 0x80}
	h265Enh := func(key bool, nals ...[]byte) []byte { return w.H265Enhanced(key, 0, nals...) }
	return []bridgeCase{
		{name: "h264_aac_two_gops", pre: h264Basic(), live: []bridgeMsg{vmsg(200, w.H264Inter()), amsg(115, w.AACFrame())}},
		{name: "h264_cts", pre: []bridgeMsg{
			dmsg(metaOf(codecIDH264, codecIDAAC)), vmsg(0, w.H264Config()), amsg(0, w.AACConfig()),
			vmsg(0, w.H264Frame(true, 80, idr)), amsg(0, w.AACFrame()), vmsg(40, w.H264Frame(false, 120, p)),
			vmsg(80, w.H264Frame(false, -40, p)), amsg(23, w.AACFrame()), vmsg(120, w.H264Frame(false, 0, p)),
		}},
		{name: "h264_multi_nalu_packet", pre: []bridgeMsg{
			dmsg(metaOf(codecIDH264, 0)), vmsg(0, w.H264Config()),
			vmsg(0, w.H264Frame(true, 0, sei, idr)), vmsg(40, w.H264Frame(false, 0, sei, p)),
			vmsg(80, w.H264Frame(true, 0, sps, pps, idr)), vmsg(120, w.H264Frame(false, 0, p, p)),
		}},
		{name: "h264_video_only", pre: []bridgeMsg{
			dmsg(metaOf(codecIDH264, 0)), vmsg(0, w.H264Config()),
			vmsg(0, w.H264Key()), vmsg(40, w.H264Inter()), vmsg(80, w.H264Inter()),
		}, live: []bridgeMsg{vmsg(120, w.H264Inter())}},
		{name: "aac_audio_only", pre: []bridgeMsg{
			dmsg(metaOf(0, codecIDAAC)), amsg(0, w.AACConfig()),
			amsg(0, w.AACFrame()), amsg(23, w.AACFrame()), amsg(46, w.AACFrame()),
		}, live: []bridgeMsg{amsg(69, w.AACFrame())}},
		{name: "aac_48k_stereo", pre: []bridgeMsg{
			dmsg(w.Obj(w.P("duration", w.Num(0)), w.P("audiocodecid", w.Num(codecIDAAC)), w.P("audiosamplerate", w.Num(48000)),
				w.P("audiosamplesize", w.Num(16)), w.P("stereo", w.Bool(true)))),
			amsg(0, w.AAC48Config()), amsg(0, w.AAC48Frame(1)), amsg(21, w.AAC48Frame(2)), amsg(42, w.AAC48Frame(1)),
		}},
		{name: "config_resent_before_each_key", pre: []bridgeMsg{
			dmsg(metaH264AAC()), vmsg(0, w.H264Config()), amsg(0, w.AACConfig()),
			vmsg(0, w.H264Key()), amsg(0, w.AACFrame()), vmsg(40, w.H264Inter()), amsg(23, w.AACFrame()),
			vmsg(80, w.H264Config()), vmsg(80, w.H264Key()), amsg(46, w.AACFrame()), vmsg(120, w.H264Inter()),
		}},
		{name: "video_frames_before_config", pre: []bridgeMsg{
			dmsg(metaH264AAC()), vmsg(0, w.H264Key()), vmsg(40, w.H264Inter()),
			vmsg(80, w.H264Config()), amsg(10, w.AACConfig()),
			vmsg(120, w.H264Key()), amsg(33, w.AACFrame()), vmsg(160, w.H264Inter()),
		}},
		{name: "aac_frame_before_config", once: true, pre: []bridgeMsg{
			dmsg(metaH264AAC()), vmsg(0, w.H264Config()), vmsg(0, w.H264Key()), amsg(0, w.AACFrame()),
			amsg(10, w.AACConfig()), vmsg(40, w.H264Inter()), amsg(33, w.AACFrame()),
		}},
		{name: "metadata_after_media", pre: []bridgeMsg{
			vmsg(0, w.H264Config()), amsg(0, w.AACConfig()), vmsg(0, w.H264Key()), amsg(0, w.AACFrame()),
			dmsg(metaH264AAC()), vmsg(40, w.H264Inter()), amsg(23, w.AACFrame()),
		}},
		{name: "metadata_plain_onmetadata", pre: append([]bridgeMsg{plainMeta(metaH264AAC())}, h264Basic()[1:]...)},
		{name: "no_metadata", once: true, pre: h264Basic()[1:]},
		{name: "h265_legacy_aac", pre: h265Script(metaOf(codecIDH265, codecIDAAC), w.H265ConfigLegacy(),
			func(key bool, nals ...[]byte) []byte { return w.H265Legacy(key, 0, nals...) })},
		{name: "h265_enhanced_aac", pre: h265Script(metaOf(fourccIDHEVC, codecIDAAC), w.H265ConfigEnhanced(), h265Enh)},
		{name: "h265_enhanced_no_cts", pre: h265Script(metaOf(fourccIDHEVC, codecIDAAC), w.H265ConfigEnhanced(),
			func(key bool, nals ...[]byte) []byte { return w.H265EnhancedNoCTS(key, nals...) })},
		{name: "h265_enhanced_codec_name_string", pre: h265Script(
			w.Obj(w.P("duration", w.Num(0)), w.P("videocodecid", w.Str("hvc1")), w.P("audiocodecid", w.Num(codecIDAAC)),
				w.P("audiosamplerate", w.Num(44100)), w.P("audiosamplesize", w.Num(16)), w.P("stereo", w.Bool(false))),
			w.H265ConfigEnhanced(), h265Enh)},
		{name: "h265_enhanced_seq_end", pre: append(h265Script(metaOf(fourccIDHEVC, codecIDAAC), w.H265ConfigEnhanced(), h265Enh),
			vmsg(160, append(w.H265EnhancedSeqEnd(), 0)), vmsg(200, w.H265ConfigEnhanced()), vmsg(200, w.H265Enhanced(true, 0, w.H265IDR())))},
		{name: "h265_enhanced_header_only_packet", once: true, pre: append(h265Script(metaOf(fourccIDHEVC, codecIDAAC), w.H265ConfigEnhanced(), h265Enh),
			vmsg(160, w.H265EnhancedSeqEnd()))},
		{name: "h265_enhanced_wrong_fourcc", once: true, pre: append(h265Script(metaOf(fourccIDHEVC, codecIDAAC), w.H265ConfigEnhanced(), h265Enh),
			vmsg(160, append([]byte{0x91, 'a', 'v', '0', '1', 0, 0, 0}, 1, 2, 3, 4, 5)))},
		{name: "opus_enhanced", pre: opusScript(metaOf(codecIDH264, fourccIDOpusNum), w.OpusConfigEnhanced(), w.OpusFrameEnhanced)},
		{name: "opus_legacy", pre: opusScript(metaOf(codecIDH264, codecIDOpus), nil, w.OpusFrameLegacy)},
		{name: "g711a_h264", pre: []bridgeMsg{
			dmsg(w.Obj(w.P("duration", w.Num(0)), w.P("width", w.Num(64)), w.P("height", w.Num(48)), w.P("videocodecid", w.Num(codecIDH264)),
				w.P("framerate", w.Num(25)), w.P("audiocodecid", w.Num(codecIDG711A)), w.P("audiosamplerate", w.Num(8000)),
				w.P("audiosamplesize", w.Num(16)), w.P("stereo", w.Bool(false)))),
			vmsg(0, w.H264Config()), vmsg(0, w.H264Key()), amsg(0, w.G711Frame(true)),
			vmsg(40, w.H264Inter()), amsg(20, w.G711Frame(true)), amsg(40, w.G711Frame(true)),
		}},
		{name: "g711u_audio_only", pre: []bridgeMsg{
			dmsg(w.Obj(w.P("duration", w.Num(0)), w.P("audiocodecid", w.Num(codecIDG711U)), w.P("audiosamplerate", w.Num(8000)),
				w.P("audiosamplesize", w.Num(16)), w.P("stereo", w.Bool(false)))),
			amsg(0, w.G711Frame(false)), amsg(20, w.G711Frame(false)), amsg(40, w.G711Frame(false)),
		}},
		{name: "g711_short_audio_packets", pre: []bridgeMsg{
			dmsg(metaOf(0, codecIDG711A)), amsg(0, w.G711Frame(true)),
			amsg(20, nil), amsg(40, []byte{0x72}), amsg(60, []byte{0x72, 0xD5}), amsg(80, w.G711Frame(true)),
		}},
		{name: "opus_short_enhanced_packets", pre: []bridgeMsg{
			dmsg(metaOf(0, fourccIDOpusNum)), amsg(0, w.OpusConfigEnhanced()), amsg(0, w.OpusFrameEnhanced(1)),
			amsg(20, []byte{0x90}), amsg(40, []byte{0x91, 'O'}), amsg(60, []byte{0x91, 'O', 'p', 'u', 's'}), amsg(80, w.OpusFrameEnhanced(2)),
		}},
	}
}

// bridgeEdgeScripts 是边界桥接用例的脚本清单：元数据缺编码号、首个包的编码官方不支持、
// 元数据声明了视频但实际只有音频、元数据里的码率字段、高档 H.264 的 avcC 不带扩展字节、第一个视频包的增强头被截断。
// direct 为真时是直通组，会多一条只在直通下有意义的用例。
// 允许超长：这是用例清单，拆开只会让同类用例分散。
func bridgeEdgeScripts(direct bool) []bridgeCase {
	// 编码号 2（Sorenson H.263）的视频包、音频格式 5（Nellymoser）的音频包：官方版都不支持，不会建轨。
	unknownVideo := []byte{0x12, 0x01, 0x00, 0x00, 0x00, 0xDE, 0xAD}
	unknownAudio := []byte{0x5E, 0x01, 0x02}
	// 只有时长和宽高、没有任何编码号的元数据：官方版认为它无效，轨道改由媒体包决定，登记后再重建元数据。
	noCodec := w.Obj(w.P("duration", w.Num(0)), w.P("width", w.Num(64)), w.P("height", w.Num(48)))
	h265Legacy := func(key bool, nals ...[]byte) []byte { return w.H265Legacy(key, 0, nals...) }
	out := []bridgeCase{
		{name: "meta_no_codec_ids", pre: append([]bridgeMsg{dmsg(noCodec)}, h264Basic()[1:]...)},
		{name: "meta_no_codec_ids_unknown_first_packets", pre: []bridgeMsg{
			dmsg(noCodec), vmsg(0, unknownVideo), amsg(0, unknownAudio),
			vmsg(0, w.H265ConfigLegacy()), amsg(0, w.AACConfig()),
			vmsg(0, h265Legacy(true, w.H265IDR())), amsg(0, w.AACFrame()),
			vmsg(40, h265Legacy(false, w.H265P())), amsg(23, w.AACFrame()),
			vmsg(80, h265Legacy(true, w.H265CRA())), amsg(46, w.AACFrame()),
		}},
		{name: "meta_datarate_fields", pre: append([]bridgeMsg{dmsg(metaOf(codecIDH264, codecIDAAC,
			w.P("videodatarate", w.Num(800)), w.P("audiodatarate", w.Num(64))))}, h264Basic()[1:]...)},
		// 高档 H.264 的序列头里 avcC 不带 High 档扩展字节：看重新封装时官方版是转发原样还是按参数集重新生成。
		{name: "h264_high_profile_avcc_without_ext", pre: []bridgeMsg{
			dmsg(metaH264AAC()), vmsg(0, w.H264HighConfig()), amsg(0, w.AACConfig()),
			vmsg(0, w.H264HighKey()), amsg(0, w.AACFrame()), vmsg(40, w.H264HighInter()), amsg(23, w.AACFrame()),
		}},
		// 第一个视频包是被截断的增强头（带增强标志，但不足 5 字节，或正好 5 字节只有头）：看官方版是忽略还是断开推流。
		// 零长度的消息在分块层就被丢掉，到不了这里，所以不用测空包。
		{name: "video_short_enhanced_first_packet", once: true, pre: []bridgeMsg{
			dmsg(noCodec), vmsg(0, []byte{0x90}), vmsg(0, w.H264Config()), amsg(0, w.AACConfig()),
			vmsg(0, w.H264Key()), amsg(0, w.AACFrame()),
		}},
		{name: "video_header_only_enhanced_first_packet", once: true, pre: []bridgeMsg{
			dmsg(noCodec), vmsg(0, []byte{0x90, 'h', 'v', 'c', '1'}), vmsg(0, w.H264Config()), amsg(0, w.AACConfig()),
			vmsg(0, w.H264Key()), amsg(0, w.AACFrame()),
		}},
	}
	if direct {
		out = append(out, bridgeCase{name: "meta_declares_video_audio_only", pre: []bridgeMsg{
			dmsg(metaH264AAC()), amsg(0, w.AACConfig()),
			amsg(0, w.AACFrame()), amsg(23, w.AACFrame()), amsg(46, w.AACFrame()),
		}, live: []bridgeMsg{amsg(69, w.AACFrame()), amsg(92, w.AACFrame())}})
	}
	return out
}

// bridgeEdgeCases 把边界脚本变成用例。
func bridgeEdgeCases(direct bool) []rtmpCase { return casesOf(bridgeEdgeScripts(direct)) }

// bridgeOverlays 返回桥接用例组共用的配置覆盖：缩短等流时间，再加上各组自己的覆盖。
func bridgeOverlays(extra ...string) []harness.ConfigOverlay {
	return overlays(append([]string{"general", "maxStreamWaitMS", strconv.Itoa(cmdStreamWait)}, extra...)...)
}

// BridgeGroups 返回桥接用例组：同一份脚本在不同的 rtmp 配置下各录一份金样。
// 直通组（默认配置）看原包转发，重新封装组（directProxy=0）看解复用再封装的结果，
// 传统组（directProxy=0 且 enhanced=0）看国内扩展的封装方式。
// 边界组（直通、重新封装各一份）看元数据缺编码号、首个包编码不支持等异常推流下的表现。
func BridgeGroups() []RTMPGroup {
	run := plain(bridgeCases, maskServerName())
	edge := func(direct bool) func(*harness.Case, *harness.HookServer) {
		return plain(func() []rtmpCase { return bridgeEdgeCases(direct) }, maskServerName())
	}
	return append([]RTMPGroup{
		{Name: "TestRTMP_bridge", Start: harness.StartOptions{ExtraOverlays: bridgeOverlays()}, Run: run},
		{Name: "TestRTMP_bridgeRemux", Start: harness.StartOptions{ExtraOverlays: bridgeOverlays("rtmp", "directProxy", "0")}, Run: run},
		{Name: "TestRTMP_bridgeLegacy", Start: harness.StartOptions{ExtraOverlays: bridgeOverlays("rtmp", "directProxy", "0", "rtmp", "enhanced", "0")}, Run: run},
		{Name: "TestRTMP_bridgeEdge", Start: harness.StartOptions{ExtraOverlays: bridgeOverlays()}, Run: edge(true)},
		{Name: "TestRTMP_bridgeEdgeRemux", Start: harness.StartOptions{ExtraOverlays: bridgeOverlays("rtmp", "directProxy", "0")}, Run: edge(false)},
	}, codecGroups()...)
}
