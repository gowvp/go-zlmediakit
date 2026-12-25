package webrtc

import (
	"encoding/binary"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	pionrtp "github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	pion "github.com/pion/webrtc/v4"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtspserver"
)

const (
	// rtpExtensionBit 是 RTP 首字节里「带头扩展」的标记位。
	rtpExtensionBit = 0x10
	// rtpFixedHeader 是 RTP 固定头的长度，rtpExtensionHeader 是扩展段开头的类型和长度字段。
	rtpFixedHeader     = 12
	rtpExtensionHeader = 4
)

// rtspMedia 按官方 RtcSession::toRtspSdp 的做法，把应答里实际启用的音视频段改写成 RTSP 播放用的媒体段：
// 每段只留协商出的首选编码的 rtpmap 和 fmtp，协议是 RTP/AVP，control 是 trackID=<该段在启用段里的序号>，
// 并带上和应答一致的 extmap。官方对外列出的顺序是视频在前、音频在后；同一类型有多个启用段时只保留最后一个
// （RtspMediaSource::setSdp 经 SdpParser::toString 的结果），序号仍按所有启用段计数。没有可用媒体时返回空串。
func (pub *publisher) rtspMedia(offer *sdp.SessionDescription, cfg Settings) string {
	last := map[media.TrackType]int{}
	index := map[int]int{}
	n := 0
	for i, tr := range pub.plans {
		if !tr.active || i >= len(offer.MediaDescriptions) {
			continue
		}
		last[tr.codec.TrackType()] = i
		index[i] = n
		n++
	}
	var video, audio strings.Builder
	for i, tr := range pub.plans {
		kind := tr.codec.TrackType()
		if !tr.active || i >= len(offer.MediaDescriptions) || last[kind] != i {
			continue
		}
		out := &video
		if kind == media.TrackAudio {
			out = &audio
		}
		tr.writeRTSPMedia(out, offer.MediaDescriptions[i], cfg, index[i])
	}
	return video.String() + audio.String()
}

// announcedMids 返回每类轨道被 rtspMedia 公布的那一段在 offer 里的编号（mid），同类型取最后一个启用段。
func (pub *publisher) announcedMids(offer *sdp.SessionDescription) map[media.TrackType]string {
	mids := map[media.TrackType]string{}
	for i, tr := range pub.plans {
		if !tr.active || i >= len(offer.MediaDescriptions) {
			continue
		}
		if mid, ok := offer.MediaDescriptions[i].Attribute("mid"); ok {
			mids[tr.codec.TrackType()] = mid
		}
	}
	return mids
}

// writeRTSPMedia 写出一个 RTSP 媒体段，extmap、rtpmap 和 fmtp 与应答里公布的完全一致。
func (tr *playTrack) writeRTSPMedia(b *strings.Builder, md *sdp.MediaDescription, cfg Settings, index int) {
	pt := strconv.Itoa(int(tr.plan.PayloadType))
	fmt.Fprintf(b, "m=%s 0 RTP/AVP %s\r\n", md.MediaName.Media, pt)
	writeExtmaps(b, md, cfg.RembBitRate == 0)
	fmt.Fprintf(b, "a=rtpmap:%s %s\r\n", pt, tr.rtpmapDesc())
	if fmtp := tr.formatParams(md, cfg); fmtp != "" {
		fmt.Fprintf(b, "a=fmtp:%s %s\r\n", pt, fmtp)
	}
	fmt.Fprintf(b, "a=control:trackID=%d\r\n", index)
}

// rtpmapDesc 返回 rtpmap 里「编码/时钟/参数」部分，应答和 RTSP 描述共用，保证两处文字一致。
func (tr *playTrack) rtpmapDesc() string {
	desc := tr.plan.Name + "/" + strconv.Itoa(int(tr.plan.ClockRate))
	if tr.plan.EncodingParameters == "" && (tr.plan.Name == "PCMA" || tr.plan.Name == "PCMU") {
		desc += "/1"
	}
	if tr.plan.EncodingParameters != "" {
		desc += "/" + tr.plan.EncodingParameters
	}
	return desc
}

// RTSPMedia 实现 rtsp.MediaProvider：RTSP 播放直接使用协商应答里的编码描述，会话结束后仍返回最后一次协商的结果。
func (pub *publisher) RTSPMedia() string { return pub.rtspSDP }

// PlaybackTracks 实现 rtsp 包的轨道快照接口：关闭 rtsp.directProxy 后，RTSP 播放描述由复用器里的轨道生成，
// 和官方由 RtspMuxer 生成描述的做法一致。
func (pub *publisher) PlaybackTracks(ready bool) []media.Track {
	return pub.mux.Sink().PlaybackTracks(ready)
}

// openRaw 在直通时按协商出的媒体段创建原始 RTSP 输出，和官方 WebRtcPusher 直接写 RTSP 源的做法一致。
// 合并写配置每个包重新取一次，热加载后立即生效。没有直通时什么也不做。
func (pub *publisher) openRaw() error {
	if pub.rtspSDP == "" {
		return nil
	}
	// writer claim 的唯一键不含Params；对外RTSP源及Hook仍保留推流请求参数。
	tuple := pub.outputTuple()
	tuple.Params = pub.Info.Params
	raw, err := rtspserver.NewRawStream(tuple, pub.snap.Bool("general.enableVhost"), pub.rtspSDP)
	if err != nil {
		return err
	}
	raw.Merge = func() rtspserver.MergeConfig {
		snap := pub.manager.cfg.Snapshot()
		return rtspserver.MergeConfig{MergeWriteMS: snap.Int("general.mergeWriteMS"), LowLatency: snap.Bool("rtsp.lowLatency")}
	}
	pub.raw = raw
	return nil
}

// writeRaw 把推流端的一个 RTP 包原样写进直通输出，没有直通输出时丢弃。
// 官方 WebRtcPusher::onRecvRtp 传 key_pos=false 给 RtspMediaSourceImp::onWrite，
// 再由 onWrite 内部的提升逻辑决定最终值：在所有轨道就绪且没有任何转协议输出时，
// 把每个视频包都当作关键帧起点（key_pos = rtp->type == TrackVideo）。
// Go 版的 caller 传入 decoder 的 key 判定（IDR 为 true），这里先归零再走提升，
// 和官方两步行为对齐。
//
// 首个视频关键帧到达时从 RTP 负载中提取 SPS/PPS 注入 RTSP SDP，
// 和官方 H264Sdp 包含 sprop-parameter-sets 的行为一致。
//
// pion 通常把 SPS+PPS+IDR 合成 STAP-A(24) 一个 RTP 包；
// 也兼容独立 SPS(7)、PPS(8) 包的情形：暂存到 keyBuf，
// 等 IDR（或下一个非参数集视频包）到达时一起以 WriteGroup 原子写入，
// 防止音频协程在两个视频写入之间触发 merge-write 刷出。
func (pub *publisher) writeRaw(p *rtp.Packet, key bool) {
	if pub.raw == nil {
		return
	}
	// 官方 WebRtcPusher::onRecvRtp 总是传 key_pos=false，Go 的 caller 传 decoder 结果，
	// 先归零对齐 oracle 的 caller 行为，再由下面的提升逻辑决定最终值。
	key = false
	// 官方 RtspMediaSourceImp::onWrite:55-74 在无转协议输出时每个视频包标 key。
	if p.Type == media.TrackVideo && pub.mux.Sink().AllTrackReady() && !pub.mux.IsEnabled() {
		key = true
	}
	if p.Type == media.TrackVideo && !pub.spropDone.Load() {
		pub.tryExtractSprop(p)
	}
	if p.Type == media.TrackVideo && isH264ParamSet(p) {
		pub.keyBuf = append(pub.keyBuf, rtspserver.RawPacket{P: p, Key: key})
		return
	}
	if len(pub.keyBuf) > 0 {
		group := append(pub.keyBuf, rtspserver.RawPacket{P: p, Key: key})
		pub.raw.WriteGroup(group)
		pub.keyBuf = pub.keyBuf[:0]
	} else {
		pub.raw.Write(p, key)
	}
}

// isH264ParamSet 判断 RTP 包的 H264 负载是否是 SPS(7) 或 PPS(8) 参数集。
func isH264ParamSet(p *rtp.Packet) bool {
	payload := rtpPayload(p)
	if len(payload) == 0 {
		return false
	}
	nalType := payload[0] & 0x1F
	return nalType == 7 || nalType == 8
}

// tryExtractSprop 从视频 RTP 包的 H264 负载中提取 SPS/PPS 并注入 RTSP SDP。
// pion 默认不使用 STAP-A，SPS(7)、PPS(8)、IDR(5) 各自独立打包但共享同一时间戳。
// 也兼容 STAP-A(24) 模式：一个 STAP-A 里同时包含 SPS+PPS+IDR。
// 由 spropDone 原子标记去重，拿到 SPS+PPS 后只注入一次。
func (pub *publisher) tryExtractSprop(p *rtp.Packet) {
	payload := rtpPayload(p)
	if len(payload) == 0 {
		return
	}
	nalType := payload[0] & 0x1F
	switch nalType {
	case 7:
		pub.rawSPS = append(pub.rawSPS[:0], payload...)
	case 8:
		pub.rawPPS = append(pub.rawPPS[:0], payload...)
	case 24:
		pub.parseSTAPA(payload)
	}
	if len(pub.rawSPS) > 0 && len(pub.rawPPS) > 0 {
		pub.raw.UpdateSprop(pub.rawSPS, pub.rawPPS)
		pub.spropDone.Store(true)
		slog.Info("WHIP 直通注入 sprop-parameter-sets", "sps_len", len(pub.rawSPS), "pps_len", len(pub.rawPPS))
	}
}

// parseSTAPA 从 STAP-A 负载中提取 SPS/PPS NAL 单元。
func (pub *publisher) parseSTAPA(payload []byte) {
	data := payload[1:]
	for len(data) > 2 {
		sz := int(binary.BigEndian.Uint16(data[:2]))
		data = data[2:]
		if sz > len(data) {
			break
		}
		switch data[0] & 0x1F {
		case 7:
			pub.rawSPS = append(pub.rawSPS[:0], data[:sz]...)
		case 8:
			pub.rawPPS = append(pub.rawPPS[:0], data[:sz]...)
		}
		data = data[sz:]
	}
}

// rtpPayload 返回 RTP 包去掉固定头和扩展后的 H264 负载。
func rtpPayload(p *rtp.Packet) []byte {
	raw := p.RTP()
	if len(raw) <= rtpFixedHeader {
		return nil
	}
	payload := raw[rtpFixedHeader:]
	if raw[0]&rtpExtensionBit != 0 && len(payload) > rtpExtensionHeader {
		extLen := int(binary.BigEndian.Uint16(payload[2:4]))
		skip := rtpExtensionHeader + extLen*4
		if skip >= len(payload) {
			return nil
		}
		payload = payload[skip:]
	}
	return payload
}

// announced 判断接收端对应的轨道是不是 RTSP 描述里公布的那一条：同类型有多个启用段时只公布最后一个，
// 其余段的包不能混进同一条 RTSP 轨道，否则播放端会收到两个同步源交错的包而无法解码。
func (p *player) announced(receiver *pion.RTPReceiver, kind media.TrackType) bool {
	for _, tr := range p.pc.GetTransceivers() {
		if tr.Receiver() == receiver {
			return tr.Mid() == p.push.rawMids[kind]
		}
	}
	return false
}

// midExtensionID 取协商出的 mid 扩展编号，没有协商时返回 0。
func midExtensionID(exts []pion.RTPHeaderExtensionParameter) uint8 {
	for _, e := range exts {
		if e.URI == sdp.SDESMidURI {
			return uint8(e.ID)
		}
	}
	return 0
}

// clearExtension 把 RTP 包里指定编号的头扩展原地清零（变成填充），包长不变。
// 官方收到 mid 扩展后就清掉它，因为转发出去的描述里媒体段编号可能不同；id 为 0 或包里没有它时不改动。
func clearExtension(raw []byte, id uint8) {
	var h pionrtp.Header
	if id == 0 || len(raw) == 0 || raw[0]&rtpExtensionBit == 0 {
		return
	}
	if _, err := h.Unmarshal(raw); err != nil || h.GetExtension(id) == nil {
		return
	}
	oneByte := h.ExtensionProfile == pionrtp.ExtensionProfileOneByte
	if !oneByte && h.ExtensionProfile != pionrtp.ExtensionProfileTwoByte {
		return
	}
	pos := rtpFixedHeader + 4*len(h.CSRC) + rtpExtensionHeader
	end := min(len(raw), pos+4*int(binary.BigEndian.Uint16(raw[pos-2:])))
	for pos < end {
		if raw[pos] == 0 {
			pos++
			continue
		}
		cur, size := raw[pos]>>4, 2+int(raw[pos]&0x0f)
		if !oneByte {
			if pos+1 >= end {
				return
			}
			cur, size = raw[pos], 2+int(raw[pos+1])
		}
		if cur == id {
			clear(raw[pos:min(pos+size, end)])
		}
		pos += size
	}
}
