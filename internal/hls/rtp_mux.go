package hls

import "github.com/gowvp/go-zlmediakit/internal/media"

// RTPTransportStream 只复用 TS 封装，不创建 HLS 文件。每个发送器独占一个实例并串行调用。
type RTPTransportStream struct{ mux *mpegMuxer }

// NewRTPTransportStream 将封装结果直接交给 RTP 分片器，避免重复实现 TS 表和 PES。
func NewRTPTransportStream(write func([]byte, uint64, bool)) *RTPTransportStream {
	return &RTPTransportStream{mux: newMPEGMuxer(write)}
}

// AddTrack 复用 TS 支持的轨道集合，确保流编号与切片路径相同。
func (s *RTPTransportStream) AddTrack(t media.Track) bool { return s.mux.addTrack(t) }

// InputFrame 使用同一套音视频时间戳规则，避免音频导致视频时钟回退。
func (s *RTPTransportStream) InputFrame(f media.Frame) bool { return s.mux.inputFrame(f) }

// Flush 在结束时送出最后一个访问单元，避免最后一帧留在合帧器里。
func (s *RTPTransportStream) Flush() { s.mux.flush() }

// AnnexBMerger 给 PS 外发复用 TS 同样的 Annex-B 合帧规则，每条视频轨道独占一份。
type AnnexBMerger struct{ merger frameMerger }

// Input 返回上一个完整访问单元，尚未凑齐时不输出。
func (m *AnnexBMerger) Input(f media.Frame) (*media.Frame, bool) {
	return mergedVideo(m.merger.input(f))
}

// Flush 取出流末尾仍在缓存的访问单元，保持最后一个 NAL 的时间戳。
func (m *AnnexBMerger) Flush() (*media.Frame, bool) { return mergedVideo(m.merger.flush()) }

// mergedVideo 把封装器的私有缓存换成共享帧表示，供 PS 复用器按原始帧时间写入。
func mergedVideo(f *mergedFrame) (*media.Frame, bool) {
	if f == nil {
		return nil, false
	}
	return &media.Frame{PTS: f.pts, DTS: f.dts, Data: f.data}, f.key
}
