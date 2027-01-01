package webrtc

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/traffic"
	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	pion "github.com/pion/webrtc/v4"
)

// pushReportBuffer 覆盖单个媒体包对应的控制报文，复用缓存避免每包分配。
const pushReportBuffer = 2048

// rtcFlow 随一条媒体连接创建，各轨道并发收发，控制信令和 ICE 保活不计入流量。
type rtcFlow struct {
	interceptor.NoOp
	hooks   *hook.Client
	info    media.MediaInfo
	session hook.Session
	started time.Time
	seq     uint64
	total   atomic.Uint64
	counter *traffic.Counter
	mode    string
}

// newFlow 只为有回调客户端的推拉会话创建计数器，保留原始 RTC 地址和查询参数。
func (m *Manager) newFlow(info media.MediaInfo, hooks *hook.Client, mode string) *rtcFlow {
	var counter *traffic.Counter
	if mode != "talk" {
		counter = m.Traffic.Open(traffic.Key{Vhost: info.Vhost, App: info.App, Stream: info.Stream})
	}
	if hooks == nil && counter == nil {
		return nil
	}
	return &rtcFlow{hooks: hooks, info: info, started: time.Now(), seq: m.flowSeq.Add(1), counter: counter, mode: mode}
}

// NewInterceptor 每个 PeerConnection 都有自己的注册表，各条音视频轨道共用这一份统计。
func (f *rtcFlow) NewInterceptor(string) (interceptor.Interceptor, error) { return f, nil }

// BindLocalStream 在重传拦截器和网络之间统计明文 RTP，包括重发，排除 SRTP 加密附加字节。
func (f *rtcFlow) BindLocalStream(_ *interceptor.StreamInfo, out interceptor.RTPWriter) interceptor.RTPWriter {
	return interceptor.RTPWriterFunc(func(h *rtp.Header, b []byte, a interceptor.Attributes) (int, error) {
		n, err := out.Write(h, b, a)
		if err == nil {
			size := h.MarshalSize() + len(b)
			f.total.Add(uint64(size))
			if f.counter != nil && f.mode == "play" {
				f.counter.Out(size)
			}
		}
		return n, err
	})
}

// BindRemoteStream 在解包前累计接收的 RTP 包，保留分片头和扩展。
func (f *rtcFlow) BindRemoteStream(_ *interceptor.StreamInfo, in interceptor.RTPReader) interceptor.RTPReader {
	return interceptor.RTPReaderFunc(func(b []byte, a interceptor.Attributes) (int, interceptor.Attributes, error) {
		n, attr, err := in.Read(b, a)
		f.total.Add(uint64(n))
		if f.counter != nil && f.mode == "push" {
			f.counter.In(n)
		}
		return n, attr, err
	})
}

// BindRTCPReader 只计入站的 RTCP，和 WebRtcTransport 的收发口径一致。
func (f *rtcFlow) BindRTCPReader(in interceptor.RTCPReader) interceptor.RTCPReader {
	return interceptor.RTCPReaderFunc(func(b []byte, a interceptor.Attributes) (int, interceptor.Attributes, error) {
		n, attr, err := in.Read(b, a)
		f.total.Add(uint64(n))
		if f.counter != nil && f.mode == "push" {
			f.counter.In(n)
		}
		return n, attr, err
	})
}

// readPushReports 持续读取推流端的控制包，让 Pion 的入站拦截器能收到它们。连接关闭时读操作会退出。
func (p *player) readPushReports(receiver *pion.RTPReceiver, rid string) {
	var buf [pushReportBuffer]byte
	for p.ctx.Err() == nil {
		var err error
		if rid == "" {
			_, _, err = receiver.Read(buf[:])
		} else {
			_, _, err = receiver.ReadSimulcast(buf[:], rid)
		}
		if err != nil {
			if p.ctx.Err() == nil {
				slog.Debug("WebRTC 推流控制包读取结束", "err", err)
			}
			return
		}
	}
}

// rememberPeer 在握手完成后保留选择的媒体对端。固定官方版销毁时已移除 ICE 地址，实测会漏报。
func (f *rtcFlow) rememberPeer(pc *pion.PeerConnection) {
	pair, err := pc.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
	if err != nil || pair == nil {
		slog.Warn("读取媒体对端失败", "err", err)
		return
	}
	peer := pair.Remote
	f.session = hook.Session{IP: peer.Address, Port: int(peer.Port), ID: fmt.Sprintf("%d-%d", f.seq, peer.Port)}
}

// report 只由会话的清理协程调用一次，按断开时生效的阈值判断。没有建立媒体连接时不报。
func (f *rtcFlow) report(player bool) {
	total := f.total.Load()
	if f.hooks == nil || f.session.ID == "" || !f.hooks.FlowThresholdReached(total) {
		return
	}
	go f.hooks.FlowReport(context.Background(), f.info, f.session, total, uint64(time.Since(f.started)/time.Second), player)
}
