package webrtc

import (
	"errors"
	"slices"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/pion/sdp/v3"
)

// maxRIDLen 对应单字节 RTP 头扩展的最大长度。
const maxRIDLen = 16

// inboundFrame 把解密轨道的 RID 和 SSRC 一起交给会话协程，避免多层视频交错到同一条流。
type inboundFrame struct {
	frame media.Frame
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
	_, err := layer.mux.Sink().InputFrame(item.frame)
	return err
}

// newLayer 每层独立持有输出和反馈来源，关闭仍由唯一的推流会话负责。
func (pub *publisher) newLayer(item inboundFrame) *publisher {
	req := pub.PublishRequest
	req.Info.Stream = req.outputTuple().Stream + "_" + item.rid
	req.Option.StreamReplace = ""
	layer := &publisher{manager: pub.manager, pc: pub.pc, PublishRequest: req, snap: pub.snap, plans: pub.plans, cancel: pub.cancel}
	layer.videoSSRC.Store(item.ssrc)
	return layer
}
