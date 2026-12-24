package rtsp

import (
	"context"
	"errors"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/pion/rtcp"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/proxy"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/rtmpmedia"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/version"
)

const (
	// 采用 config.ini 默认的音视频 RTP 包上限。
	publishVideoMTU = 1400
	publishAudioMTU = 600
	// 官方推流端每条轨道每五秒发一次发送报告和来源说明。
	reportInterval = 5 * time.Second
)

// publishStream 复用本地解复用器读取配置和帧，只在当前媒体包内暂存输出。
type publishStream struct {
	demux    *rtmpmedia.Demuxer
	tracks   []*SDPTrack
	frames   []media.Frame
	channels [2]*publishTrack
	first    *rtmp.Packet
	packets  *ring.Subscriber[*rtp.Packet]
	input    *ring.Subscriber[media.FrameRef]
}

type publishTrack struct {
	encode  func(media.Frame) []*rtp.Packet
	channel uint8
	udp     *publishUDP
	mu      sync.Mutex
	reports *rtp.SendContext
	last    time.Time
}

// OnTrack 由 prepare 在配置完整后统一读取轨道，避免使用尚未加载的参数集。
func (s *publishStream) OnTrack(media.Track) {}

// OnTracksDone 仅代表解复用器已识别轨道，后续仍需检查配置是否就绪。
func (s *publishStream) OnTracksDone() {}

// OnFrame 批量保留一包里的所有 NAL，等解复用结束再写网络以便返回完整的写错误。
func (s *publishStream) OnFrame(f media.Frame) error { s.frames = append(s.frames, f); return nil }

// readSourcePacket 将统一接口的一包数据交给现有媒体解复用器，不重复解析 FLV 包头。
func readSourcePacket(ctx context.Context, src proxy.MediaSource) (*rtmp.Packet, error) {
	typ, stamp, payload, err := src.ReadPacket(ctx)
	if err != nil {
		return nil, err
	}
	return rtmp.NewForwardedPacket(typ, payload, stamp), nil
}

// prepare 消费源开头的配置帧，保留第一包媒体供 RECORD 成功后立即发送。
func (s *publishStream) prepare(ctx context.Context, src proxy.MediaSource) error {
	ctx, cancel := context.WithTimeout(ctx, clientTimeout)
	defer cancel()
	s.demux = rtmpmedia.NewDemuxer(rtmpmedia.Config{}, s, nil)
	if meta, ok := src.MetaData(); ok {
		s.demux.LoadMetaData(meta)
	}
	for {
		pkt, err := readSourcePacket(ctx, src)
		if err != nil {
			return err
		}
		if !pkt.IsConfigFrame() {
			s.first = pkt
			break
		}
		if err := s.demux.InputRtmp(pkt); err != nil {
			return err
		}
		s.frames = nil
		if tracks := s.demux.Tracks(); len(tracks) == 2 && tracks[0].Ready() && tracks[1].Ready() {
			break
		}
	}
	return s.describe()
}

// describe 根据源实际提供的参数集生成各条轨道，缺少配置时不能发送 ANNOUNCE。
func (s *publishStream) describe() error {
	var body strings.Builder
	desc := MediaDescription{StapA: true}
	for i, tr := range s.demux.Tracks() {
		var params [][]byte
		switch t := tr.(type) {
		case *media.H264Track:
			params = [][]byte{t.SPS(), t.PPS()}
		case *media.H265Track:
			params = [][]byte{t.VPS(), t.SPS(), t.PPS()}
		case *media.AACTrack:
			params = [][]byte{t.Config()}
		}
		if !tr.Ready() || !desc.WriteMedia(&body, i, tr.Info(), 0, params) {
			return errors.New("rtsp: 源轨道配置无效")
		}
	}
	s.tracks = ParseSDP(body.String()).AvailableTracks()
	if len(s.tracks) == 0 {
		return errors.New("rtsp: 源没有配置帧")
	}
	return nil
}

// setup 为每条轨道分配通道和发送统计，原生 RTP 已经打好包，只为转协议轨道创建打包器。
func (s *publishStream) setup(d *SDPTrack, ch uint8) error {
	t := &publishTrack{channel: ch, reports: rtp.NewSendContext(nil), last: time.Now()}
	if s.packets == nil {
		mtu := publishVideoMTU
		if d.Type == media.TrackAudio {
			mtu = publishAudioMTU
		}
		m, err := rtp.NewMaker(rtp.MakerConfig{PayloadType: uint8(d.PT), SSRC: (rand.Uint32()|1)*2 + uint32(d.Type), MTU: mtu, SampleRate: uint32(d.SampleRate), Interleaved: ch})
		if err != nil {
			return err
		}
		// 拉流端始终低延迟出包，不攒接入单元，冲出函数用不上。
		t.encode, _, err = d.NewEncoder(m, rtp.VideoOptions{StapA: true, LowLatency: true})
		if err != nil {
			return err
		}
	}
	s.channels[d.Type] = t
	return nil
}

// send 在每次写入前设置独立期限，避免慢对端长期阻塞源订阅。
func (s *publishStream) send(ctx context.Context, c *publishConn, src proxy.MediaSource) error {
	for {
		pkt := s.first
		s.first = nil
		if pkt == nil {
			var err error
			pkt, err = readSourcePacket(ctx, src)
			if err != nil {
				return err
			}
		}
		if err := s.demux.InputRtmp(pkt); err != nil {
			return err
		}
		for _, f := range s.frames {
			if err := s.sendFrame(c, f); err != nil {
				return err
			}
		}
		clear(s.frames)
		s.frames = s.frames[:0]
	}
}

// report 只在收到有效媒体后发送 SR 和 SDES，报告的 SSRC 按官方约定比媒体编号大一。
func (t *publishTrack) report(c *publishConn, p *rtp.Packet) error {
	t.mu.Lock()
	t.reports.OnRTP(p.Stamp(), uint64(time.Now().UnixMilli()), len(p.RTP()))
	if time.Since(t.last) < reportInterval || p.Stamp() == 0 {
		t.mu.Unlock()
		return nil
	}
	t.last = time.Now()
	sr := t.reports.CreateSR(p.SSRC() + 1)
	t.mu.Unlock()
	sdes, err := rtcp.NewCNAMESourceDescription(p.SSRC(), version.ServerName()).Marshal()
	if err != nil {
		return err
	}
	for _, b := range [][]byte{sr, sdes} {
		if t.udp != nil {
			if err := t.udp.write(1, b); err != nil {
				return err
			}
			continue
		}
		frame := &base.InterleavedFrame{Channel: int(t.channel) + 1, Payload: b}
		if err := c.wire.WriteInterleavedFrame(frame, make([]byte, frame.MarshalSize())); err != nil {
			return err
		}
	}
	return nil
}

// feedback 仅将对端的反馈交给对应轨道，收发协程共享的统计值由锁保护。
func (s *publishStream) feedback(f *base.InterleavedFrame) {
	for _, t := range s.channels {
		if t == nil || int(t.channel)+1 != f.Channel {
			continue
		}
		t.mu.Lock()
		for _, p := range rtp.ParseRTCP(f.Payload) {
			t.reports.OnRTCP(p)
		}
		t.mu.Unlock()
	}
}

// writePacket 保留源包内容，按当前会话协商的通道重新封装，避免改写共享缓冲。
func (t *publishTrack) writePacket(c *publishConn, p *rtp.Packet) error {
	if t.udp != nil {
		if err := t.udp.write(0, p.RTP()); err != nil {
			return err
		}
	} else {
		if err := c.SetWriteDeadline(time.Now().Add(clientTimeout)); err != nil {
			return err
		}
		if p.Data[1] == t.channel {
			if _, err := c.Write(p.Data); err != nil {
				return err
			}
		} else {
			frame := &base.InterleavedFrame{Channel: int(t.channel), Payload: p.RTP()}
			if err := c.wire.WriteInterleavedFrame(frame, make([]byte, frame.MarshalSize())); err != nil {
				return err
			}
		}
	}
	return t.report(c, p)
}
