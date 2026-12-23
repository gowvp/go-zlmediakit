package webrtc

import (
	"errors"
	"slices"
	"strings"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	pionrtp "github.com/pion/rtp"
	"github.com/pion/sdp/v3"
)

// h264TypeMask 取出单个 H264 NAL 头的类型位，不把分片或聚合包当作参数集。
const h264TypeMask = 0x1f

// maxLayerStartPackets 包含触发释放的当前包。首个多层 H264 关键帧样本是 7 包，最多只暂存 7 包。
const maxLayerStartPackets = 8

// maxRIDLen 对应单字节 RTP 头扩展的最大长度。
const maxRIDLen = 16

// inboundFrame 把解密轨道的 RID 和 SSRC 一起交给会话协程，避免多层视频交错到同一条流。
// pkt 不为空时这一项是要原样写进 RTSP 直通输出的 RTP 包，frame 无效；key 表示它是一组关键帧的开头。
type inboundFrame struct {
	frame media.Frame
	pkt   *rtp.Packet
	key   bool
	rid   string
	ssrc  uint32
}

// simulcastRIDs 按推流端顺序接受声明过的层名，输出流名只允许安全的 ASCII 字符。
func simulcastRIDs(md *sdp.MediaDescription) []string {
	value, ok := md.Attribute("simulcast")
	if !ok || !strings.HasPrefix(value, "send ") {
		return nil
	}
	declared := make(map[string]bool)
	for _, a := range md.Attributes {
		if a.Key == "rid" {
			id, dir, _ := strings.Cut(a.Value, " ")
			if strings.HasPrefix(dir, "send") {
				declared[id] = true
			}
		}
	}
	var layers []string
	for id := range strings.SplitSeq(strings.TrimPrefix(value, "send "), ";") {
		if declared[id] && validRID(id) {
			layers = append(layers, id)
			delete(declared, id)
		}
	}
	return layers
}

// validRID 按 RTP 单字节扩展限制层名长度，禁止流名混入目录字符。
func validRID(id string) bool {
	if len(id) == 0 || len(id) > maxRIDLen {
		return false
	}
	for _, r := range id {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// distribute 视频只写自己的层，音频复制给已建立的每层，单帧开销最多与协商的层数成正比。
func (pub *publisher) distribute(layers map[string]*publisher, item inboundFrame) error {
	if item.pkt != nil && len(pub.rids) > 0 {
		return nil // 多层推流的各层没有直通输出，由复用器重新打包
	}
	if len(pub.rids) > 0 && item.frame.Codec.TrackType() == media.TrackAudio {
		for _, layer := range layers {
			if _, err := layer.mux.Sink().InputFrame(item.frame); err != nil {
				return err
			}
		}
		return nil
	}
	if len(pub.rids) > 0 && !slices.Contains(pub.rids, item.rid) {
		return nil
	}
	if len(pub.rids) == 0 {
		item.rid = ""
	}
	layer := layers[item.rid]
	if layer == nil {
		layer = pub
		if item.rid != "" {
			layer = pub.newLayer(item)
		}
		if !layer.manager.claim(layer.PublishRequest) {
			return errors.New("already publishing")
		}
		layers[item.rid] = layer
		if err := layer.open(); err != nil {
			return err
		}
	}
	if item.pkt != nil {
		layer.writeRaw(item.pkt, item.key)
		return nil
	}
	_, err := layer.mux.Sink().InputFrame(item.frame)
	return err
}

// newLayer 每层独立持有输出和反馈来源，关闭仍由唯一的推流会话负责。
func (pub *publisher) newLayer(item inboundFrame) *publisher {
	req := pub.PublishRequest
	req.Info.Stream = req.outputTuple().Stream + "_" + item.rid
	req.Option.StreamReplace = ""
	layer := &publisher{manager: pub.manager, pc: pub.pc, PublishRequest: req, snap: pub.snap, plans: pub.plans, cancel: pub.cancel, stats: pub.stats}
	layer.videoSSRC.Store(item.ssrc)
	return layer
}

// layerStart 只在 H264 首包为 PPS 时等同一帧的前一号 SPS，防止排序器丢掉迟到的参数集。
// 正常首包立即透传。只在开头执行一次，最多缓存 maxLayerStartPackets-1 份报文，释放时按包数线性遍历。
// 允许超长：缓存、首包归位和透传共享同一个轨道的读取闭包，释放后不再解析 RTP。
func layerStart(send func([]byte) error) func([]byte) error {
	var first pionrtp.Packet
	var pending [][]byte
	done := false
	return func(raw []byte) error {
		if done {
			return send(raw)
		}
		if pending == nil {
			if err := first.Unmarshal(raw); err != nil || len(first.Payload) == 0 ||
				h264.NALUType(first.Payload[0]&h264TypeMask) != h264.NALUTypePPS {
				done = true
				return send(raw)
			}
			pending = append(pending, slices.Clone(raw))
			return nil
		}
		var pkt pionrtp.Packet
		sameFrame := pkt.Unmarshal(raw) == nil && len(pkt.Payload) > 0 && pkt.Timestamp == first.Timestamp &&
			pkt.SSRC == first.SSRC && pkt.PayloadType == first.PayloadType
		if sameFrame && pkt.SequenceNumber+1 == first.SequenceNumber && h264.NALUType(pkt.Payload[0]&h264TypeMask) == h264.NALUTypeSPS {
			if err := send(raw); err != nil {
				return err
			}
			raw = nil
		} else if sameFrame && pkt.SequenceNumber-first.SequenceNumber == uint16(len(pending)) && len(pending)+1 < maxLayerStartPackets {
			pending = append(pending, slices.Clone(raw))
			return nil
		}
		done = true
		for _, saved := range pending {
			if err := send(saved); err != nil {
				return err
			}
		}
		pending = nil
		if raw != nil {
			return send(raw)
		}
		return nil
	}
}
