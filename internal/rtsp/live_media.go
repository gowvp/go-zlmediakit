package rtsp

import (
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/media"
)

const (
	// dynamicPT 是官方为转协议轨道分配的首个动态负载类型。
	dynamicPT = 96
	// profileEnd 是 SPS 中 NAL 头和三个 profile 字节的总长度。
	profileEnd = 4
)

// MediaDescription 让推流和转协议播放共用同一套 SDP 参数和负载分配。
type MediaDescription struct{ StapA bool }

// WriteMedia 用发布时的配置生成媒体段，编码参数不完整时不向播放器宣告这条轨道。
func (m MediaDescription) WriteMedia(b *strings.Builder, index int, info media.TrackInfo, bitrate int, params [][]byte) bool {
	pt := dynamicPT + index
	var mapping, fmtp string
	switch info.CodecID {
	case media.CodecH264:
		if len(params) != 2 || len(params[0]) < profileEnd || len(params[1]) == 0 {
			return false
		}
		mode := 0
		if m.StapA {
			mode = 1
		}
		mapping = "H264/90000"
		encode := base64.StdEncoding.EncodeToString
		fmtp = fmt.Sprintf("packetization-mode=%d; profile-level-id=%X; sprop-parameter-sets=%s,%s", mode, params[0][1:profileEnd], encode(params[0]), encode(params[1]))
	case media.CodecAAC:
		if len(params) != 1 || info.SampleRate <= 0 || info.Channels <= 0 {
			return false
		}
		cfg, err := media.RegenerateAACConfig(params[0])
		if err != nil {
			return false
		}
		mapping = fmt.Sprintf("mpeg4-generic/%d/%d", info.SampleRate, info.Channels)
		fmtp = fmt.Sprintf("streamtype=5;profile-level-id=1;mode=AAC-hbr;sizelength=13;indexlength=3;indexdeltalength=3;config=%X", cfg)
	default:
		return false
	}
	fmt.Fprintf(b, "m=%s 0 RTP/AVP %d\r\n", info.CodecID.TrackType().String(), pt)
	if kbps := bitrate >> 10; kbps > 0 {
		fmt.Fprintf(b, "b=AS:%d\r\n", kbps)
	}
	fmt.Fprintf(b, "a=rtpmap:%d %s\r\na=fmtp:%d %s\r\na=control:trackID=%d\r\n", pt, mapping, pt, fmtp, index)
	return true
}
