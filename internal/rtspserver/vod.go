package rtspserver

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

const (
	// 官方 RtspSession 只给超过 0.1 秒的文件提供点播控制。
	vodMinDuration = 0.1
	// 部分轨道没有数据时最多等待 512 包，避免一直缓存另一轨。
	vodMaxPackets = 512
)

// vodReply 在各轨道的首包出现前缓存媒体，保证响应和实际发出的 RTP 序号一致。
type vodReply struct {
	req       *rtsp.Request
	remaining int
	want      [2]bool
	waitKey   bool
	first     [2]*rtp.Packet
	packets   []*rtp.Packet
}

// playVOD 先停止上一次发送，再订阅和控制同一文件，防止跳转后的首个关键帧在订阅前丢失。
func (s *session) playVOD(r *rtsp.Request) error {
	reply := &vodReply{req: r}
	for _, tr := range s.tracks {
		if tr.ready {
			reply.want[tr.desc.Type] = true
			reply.remaining++
		}
	}
	if reply.remaining == 0 {
		return errors.New("RTSP 尚未 SETUP")
	}
	first := s.stopPlay == nil
	if !first {
		s.stopPlay()
		s.workers.Wait()
	}
	sub, err := s.vodSubscribe(reply, first)
	if err != nil {
		return err
	}
	if first {
		s.source.AddReader()
		s.joinViewers()
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.stopPlay = cancel
	s.workers.Go(func() {
		defer sub.Close()
		s.sendVOD(ctx, sub, reply)
		if ctx.Err() == nil {
			s.Close()
		}
	})
	return nil
}

// vodSubscribe 只有首次无跳转时才重放缓存，成功跳转后从新关键帧开始，续播则沿用未发完的打包器。
func (s *session) vodSubscribe(reply *vodReply, first bool) (*ring.Subscriber[media.FrameRef], error) {
	span := reply.req.Header("Range")
	sub := s.vod.Subscribe(ring.SubOptions{NoCache: !first || span != ""})
	if speed := reply.req.Header("Scale"); speed != "" {
		s.source.SetSpeed(config.Float32(speed))
	}
	if span != "" && s.source.Seek(vodStart(span)) {
		for _, desc := range s.stream.tracks {
			if desc.Type == media.TrackVideo {
				reply.waitKey = true
			}
			if !first {
				if err := s.srv.packetizer(s.stream, desc); err != nil {
					sub.Close()
					return nil, err
				}
			}
		}
	} else if first && span != "" {
		sub.Close()
		sub = s.vod.SubscribeRTP()
	}
	s.source.Pause(false)
	return sub, nil
}

// vodStart 只取 npt 起始值，now 或非数字按零处理，过大值交给媒体源按越界处理。
func vodStart(span string) uint32 {
	_, tail, _ := strings.Cut(span, "npt=")
	start, _, ok := strings.Cut(tail, "-")
	if !ok {
		return 0
	}
	ms := config.Float32(start) * 1000
	if ms >= math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(ms)
}

// sendVOD 在发送协程里等待各轨道首包，等待期间控制连接仍能处理断开和 TEARDOWN。
func (s *session) sendVOD(ctx context.Context, sub *ring.Subscriber[media.FrameRef], reply *vodReply) {
	for {
		select {
		case <-ctx.Done():
			return
		case item, ok := <-sub.C():
			if !ok {
				return
			}
			if reply != nil && reply.waitKey {
				if !item.Data.Value().IsKey() && !item.Data.Value().IsConfig() {
					continue
				}
				reply.waitKey = false
			}
			for i, pkt := range s.encodeFrame(item.Data.Value()) {
				if ctx.Err() != nil {
					return
				}
				s.stream.latest[pkt.Type].Store(pkt)
				if reply == nil {
					if s.sendCached(pkt, packetKey(item.Data.Value(), i, pkt)) != nil {
						return
					}
					continue
				}
				if reply.collect(pkt) {
					if err := reply.flush(s); err != nil {
						return
					}
					reply = nil
				}
			}
		}
	}
}

// collect 只缓存 SETUP 选中的轨道，避免单轨播放等待未订阅的另一轨。
func (v *vodReply) collect(p *rtp.Packet) bool {
	if !v.want[p.Type] {
		return false
	}
	v.packets = append(v.packets, p)
	if v.first[p.Type] == nil {
		v.first[p.Type] = p
		v.remaining--
	}
	return v.remaining == 0 || len(v.packets) >= vodMaxPackets
}

// flush 按 SDP 顺序回复首包信息，取最早的媒体时间作为 Range 起点，再按缓存顺序发包。
func (v *vodReply) flush(s *session) error {
	var urls []string
	stamp := uint64(math.MaxUint64)
	for _, tr := range s.tracks {
		if !tr.ready {
			continue
		}
		var seq uint16
		var ts uint32
		if p := v.first[tr.desc.Type]; p != nil {
			seq, ts = p.Seq(), p.Stamp()
			stamp = min(stamp, p.NtpStamp)
		}
		urls = append(urls, fmt.Sprintf("url=%s;seq=%d;rtptime=%d", tr.url, seq, ts))
	}
	h := headers{{"Range", fmt.Sprintf("npt=%.2f-%.2f", float64(stamp)/1000, s.vod.DurationSec())}, {"RTP-Info", strings.Join(urls, ",")}}
	if scale := v.req.Header("Scale"); scale != "" {
		h = append(h, [2]string{"Scale", scale})
	}
	if err := s.ok(v.req, h); err != nil {
		return err
	}
	s.setSocketFlags()
	return s.sendBatch(v.packets)
}
