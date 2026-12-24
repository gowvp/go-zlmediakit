package rtpsender

import (
	"github.com/gowvp/go-zlmediakit/internal/hls"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
)

// MP2T 使用静态负载类型，官方不采纳外部传入的 pt。
const mp2tPayloadType = 33

// psSink 复用现有 PS 和 TS 封装器，将生成的完整帧交给同一套 RTP 分片逻辑。
type psSink struct {
	mux     *mpegps.Muxer
	ts      *hls.RTPTransportStream
	videos  []*psStream
	enc     *fragmentEncoder
	streams map[int]*psStream
	stamp   uint64
	onPkts  func([]*rtp.Packet)
}

// psStream 绑定 PS 流编号和独立的合帧器，避免两条视频的参数集交叉。
type psStream struct {
	sid   int
	merge hls.AnnexBMerger
}

// newPSSink 限定 TS 载荷为 188 的倍数，接收方可以直接逐包解复用。
func newPSSink(args Args, onPkts func([]*rtp.Packet)) (*psSink, error) {
	if args.DataType == DataTS {
		args.VideoMTU = alignTSMTU(args.VideoMTU)
		args.PayloadType = mp2tPayloadType
	}
	enc, err := newFragmentEncoder(args.SSRC, args.PayloadType, args.VideoMTU, 90000)
	if err != nil {
		return nil, err
	}
	s := &psSink{enc: enc, onPkts: onPkts}
	if args.DataType == DataTS {
		s.ts = hls.NewRTPTransportStream(s.send)
	} else {
		s.mux = mpegps.NewMuxer()
		s.streams = make(map[int]*psStream)
	}
	return s, nil
}

// alignTSMTU 扣掉 RTP 固定头后对齐到完整的 TS 包，避免把单个 TS 包拆开。
func alignTSMTU(mtu int) int {
	const header = 12
	if mtu < header+188 {
		return mtu
	}
	return header + (mtu-header)/188*188
}

// AddTrack 建立媒体轨道与 PS 流编号的对应关系，TS 交给其封装器自己管理。
func (s *psSink) AddTrack(t media.Track) bool {
	if s.ts != nil {
		return s.ts.AddTrack(t)
	}
	id := mpegIDByCodec(t.Codec())
	if id < 0 {
		return false
	}
	index := media.TrackIndex(t)
	if _, ok := s.streams[index]; ok {
		return true
	}
	sid, err := s.mux.AddStream(id)
	if err != nil {
		return false
	}
	stream := &psStream{sid: sid}
	s.streams[index] = stream
	if t.Codec().TrackType() == media.TrackVideo {
		s.videos = append(s.videos, stream)
	}
	return true
}

// AddTrackCompleted 保留统一的轨道登记入口，两个封装器均在收到第一帧后写头。
func (s *psSink) AddTrackCompleted() {}

// InputFrame 视频必须合并参数集和切片并保留起始码，否则 PS 解码器无法恢复 H264 或 H265。
func (s *psSink) InputFrame(f media.Frame) bool {
	if s.ts != nil {
		return s.ts.InputFrame(f)
	}
	typ := f.Codec.TrackType()
	stream, ok := s.streams[f.TrackIndex()]
	if !ok {
		return false
	}
	if f.Codec == media.CodecH264 || f.Codec == media.CodecH265 {
		merged, key := stream.merge.Input(f)
		if merged == nil {
			return true
		}
		s.stamp = merged.DTS
		return s.writePS(stream.sid, *merged, key)
	}
	if len(s.videos) == 0 || typ == media.TrackVideo {
		s.stamp = f.DTS
	}
	return s.writePS(stream.sid, f, f.IsKey())
}

// writePS 按 90kHz 写入真实时间戳；音视频混排时，外层 RTP 只跟随视频时钟。
func (s *psSink) writePS(sid int, f media.Frame, key bool) bool {
	flags := 0
	if key {
		flags = mpegps.FlagIDR
	}
	if f.PTS == 0 {
		f.PTS = f.DTS
	}
	data, err := s.mux.Input(sid, flags, int64(f.PTS*90), int64(f.DTS*90), f.AnnexBData())
	if err != nil {
		return false
	}
	s.send(data, s.stamp, key)
	return true
}

// send 使用相同的分片器保证同一路 PS 或 TS 的 RTP 序号连续。
func (s *psSink) send(data []byte, stamp uint64, key bool) {
	s.onPkts(s.enc.encode(media.TrackVideo, data, key, stamp))
}

// Flush 刷出最后一个访问单元，避免最后一帧丢在合并缓存里。
func (s *psSink) Flush() {
	if s.ts != nil {
		s.ts.Flush()
		return
	}
	for _, stream := range s.videos {
		if f, key := stream.merge.Flush(); f != nil {
			s.stamp = f.DTS
			s.writePS(stream.sid, *f, key)
		}
	}
}
