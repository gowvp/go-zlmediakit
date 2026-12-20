package webrtc

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/proxy"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/rtmpmedia"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
	pionrtp "github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	pion "github.com/pion/webrtc/v4"
)

// Puller 将当前连接挂到代理任务上，查询与实际拉流读取同一条传输。
type Puller struct {
	URL    string
	Config *config.Snapshot
	peer   atomic.Pointer[player]
}

// Run 为一次 WHEP 拉流创建接收器，复用推流会话的 RTP 排序、解包和 RTCP 反馈。
func (r *Puller) Run(ctx context.Context, sink proxy.MediaSink) error {
	p, err := clientPeer(ctx, r.Config)
	if err != nil {
		return err
	}
	defer p.close()
	p.push = &publisher{pc: p.pc, snap: r.Config, frames: make(chan inboundFrame)}
	p.pc.OnTrack(p.receiveTrack)
	for _, kind := range []pion.RTPCodecType{pion.RTPCodecTypeVideo, pion.RTPCodecTypeAudio} {
		tr, err := p.pc.AddTransceiverFromKind(kind, pion.RTPTransceiverInit{Direction: pion.RTPTransceiverDirectionRecvonly})
		if err != nil {
			return err
		}
		var codecs []pion.RTPCodecParameters
		for _, c := range tr.Receiver().GetParameters().Codecs {
			if strings.EqualFold(c.MimeType, pion.MimeTypeH264) || strings.EqualFold(c.MimeType, pion.MimeTypeOpus) {
				codecs = append(codecs, c)
			}
		}
		if err := tr.SetCodecPreferences(codecs); err != nil {
			return err
		}
	}
	if err = p.connectClient(r.URL, false); err != nil {
		return err
	}
	r.peer.Store(p)
	defer r.peer.Store(nil)
	return p.pullFrames(sink)
}

// pullFrames 只在当前协程写代理输出，避免音视频轨道同时修改编码器和时间戳。
// 允许超长：编码器和错误由同一协程独占，输出失败后不再写入下一帧。
func (p *player) pullFrames(sink proxy.MediaSink) error {
	var writeErr error
	mux := rtmpmedia.NewMuxer(rtmpmedia.Config{DirectProxy: true}, func(pkt *rtmp.Packet) {
		if writeErr == nil {
			writeErr = sink.WritePacket(pkt.Type, pkt.Timestamp, pkt.Payload)
		}
	})
	video := media.NewH264Track(nil, nil, nil)
	tracks := map[media.CodecID]media.Track{media.CodecH264: video, media.CodecOpus: media.NewOpusTrack(nil)}
	timer := time.NewTimer(p.timeout)
	defer timer.Stop()
	for writeErr == nil {
		select {
		case <-p.ctx.Done():
			return p.ctx.Err()
		case <-timer.C:
			return errors.New("WebRTC receive timeout")
		case item := <-p.push.frames:
			f := item.frame
			timer.Reset(p.timeout)
			if t := tracks[f.Codec]; t != nil {
				mux.OnTrack(t)
				if err := sink.SetMetaData(mux.Metadata()); err != nil {
					return err
				}
				mux.OnTracksDone()
				delete(tracks, f.Codec)
			}
			if f.IsConfig() {
				if _, err := video.Input(f); err != nil {
					return err
				}
				if video.Ready() {
					mux.RemakeConfig(rtmp.TypeVideo)
				}
			} else if err := mux.OnFrame(f); err != nil {
				return err
			}
		}
	}
	return writeErr
}

// PushSource 将本地 RTSP 媒体源通过 WHIP 发布，沿用播放端的打包器和反馈机制。
// 允许超长：会话独占信令和发送轨道，任何一步失败都在同一个出口回收。
func PushSource(ctx context.Context, s proxy.PushSession, snap *config.Snapshot) error {
	p, err := clientPeer(ctx, snap)
	if err != nil {
		return err
	}
	defer p.close()
	p.src = s.Source
	for i, t := range s.Source.Tracks(true) {
		tr := &playTrack{codec: t.Codec(), active: true}
		switch tr.codec {
		case media.CodecH264:
			tr.plan = sdp.Codec{Name: "H264", ClockRate: 90000, PayloadType: 102, Fmtp: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"}
		case media.CodecOpus:
			tr.plan = sdp.Codec{Name: "opus", ClockRate: 48000, PayloadType: 111}
		default:
			continue
		}
		if err := tr.bind(p.pc, i, snap); err != nil {
			return err
		}
		p.outputs = append(p.outputs, tr)
	}
	if len(p.outputs) == 0 {
		return errors.New(noActiveMedia)
	}
	if err := p.connectClient(s.URL, true); err != nil {
		return err
	}
	if native, ok := s.Source.Attachment().(rtspPackets); ok {
		return p.forwardPackets(native, s)
	}
	s.Published()
	timer := time.NewTimer(p.timeout)
	defer timer.Stop()
	p.play(timer)
	return errors.New("WebRTC publish stopped")
}

// rtspPackets 是 RTSP 原生源提供的只读 RTP 订阅，直接使用原始分片避免重复打包。
type rtspPackets interface {
	SubscribePackets() ([]*rtsp.SDPTrack, *ring.Subscriber[*rtp.Packet])
}

// forwardPackets 为每个 GOP 补发 SDP 中的参数集，只有实际订阅成功后才通知管理器。
// 允许超长：同一条订阅负责参数集、媒体和退出清理，不跨协程操作 RTP 订阅。
func (p *player) forwardPackets(src rtspPackets, s proxy.PushSession) error {
	p.src.AddReader()
	defer p.src.RemoveReader()
	tracks, sub := src.SubscribePackets()
	defer sub.Close()
	for _, tr := range p.outputs {
		for _, md := range tracks {
			if tr.codec != media.CodecH264 || md.Type != media.TrackVideo {
				continue
			}
			track, err := md.DecodeTrack(tr.codec)
			if err != nil {
				return err
			}
			for _, f := range track.(*media.H264Track).ConfigFrames() {
				tr.configFrames = append(tr.configFrames, f.Payload())
			}
		}
		go p.receiveReports(tr.sender)
	}
	if s.Published != nil {
		s.Published()
	}
	for {
		select {
		case <-p.ctx.Done():
			return p.ctx.Err()
		case item, ok := <-sub.C():
			if !ok {
				return sub.Err()
			}
			for _, tr := range p.outputs {
				if item.Data.Type == tr.codec.TrackType() {
					if err := tr.forwardNative(item, s.Counter); err != nil {
						return err
					}
				}
			}
		}
	}
}

// forwardNative 只处理当前媒体类型的订阅包，统计真正交给 SRTP 的数据量。
func (tr *playTrack) forwardNative(item ring.Item[*rtp.Packet], counter *proxy.PushCounter) error {
	var packet pionrtp.Packet
	if err := packet.Unmarshal(item.Data.RTP()); err != nil {
		return err
	}
	for _, part := range tr.nativePackets(packet, item.Key) {
		if err := tr.local.WriteRTP(&part); err != nil {
			return err
		}
		counter.Add(part.MarshalSize())
	}
	return nil
}

// nativePackets 在每组关键帧前补发参数集，首包丢失后接收端可以在下一组恢复。
// 每次最多插入 SPS 和 PPS 两个包，序号按 RTP 的 16 位计数自然回绕。
func (tr *playTrack) nativePackets(packet pionrtp.Packet, key bool) []pionrtp.Packet {
	packet.SequenceNumber += tr.inserted
	if !key || len(tr.configFrames) == 0 {
		return []pionrtp.Packet{packet}
	}
	out := make([]pionrtp.Packet, 0, len(tr.configFrames)+1)
	for _, data := range tr.configFrames {
		part := packet
		part.Marker = false
		part.Payload = data
		out = append(out, part)
		packet.SequenceNumber++
		tr.inserted++
	}
	return append(out, packet)
}
