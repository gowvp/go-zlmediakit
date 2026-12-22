package conformance

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

const (
	// mergeRTCPPush 是推流时长，mergeRTCPWatch 是观众读 RTCP 的时长，推流要比观察长，观察期间才不会断流。
	mergeRTCPPush  = 16 * time.Second
	mergeRTCPWatch = 13 * time.Second
	// mergeRTCPHead 是记录的开头帧个数，足以覆盖第一个发送报告和它后面的源描述。
	mergeRTCPHead = 14
	// rtcpSenderReport 是 RTCP 发送报告的包类型，报告头 8 字节后依次是 NTP 时间戳（8）、RTP 时间戳（4）、包数、字节数。
	rtcpSenderReport = 200
	rtcpSRMinLen     = 28
)

// mergeRTCPSR 是从交织帧里解析出的一个发送报告。
type mergeRTCPSR struct {
	channel int
	packets uint32
	octets  uint32
	// seen 是这个报告之前同一路媒体已经收到的 RTP 包数。
	seen int
}

// mergeRTCPCapture 累计观众读到的所有帧：按顺序的帧类型标记和解析出的发送报告。
type mergeRTCPCapture struct {
	tokens []string
	rtp    map[int]int
	srs    []mergeRTCPSR
}

// add 把一帧归类：偶数通道是 RTP，奇数通道是 RTCP；RTCP 里的发送报告同时解析包数和字节数。
func (c *mergeRTCPCapture) add(f rtspwire.RTPFrame) {
	if f.Channel%2 == 0 {
		c.rtp[f.Channel]++
		c.tokens = append(c.tokens, fmt.Sprintf("R%d", f.Channel))
		return
	}
	d := f.Data
	if len(d) < rtcpSRMinLen || d[1] != rtcpSenderReport {
		c.tokens = append(c.tokens, fmt.Sprintf("X%d", f.Channel))
		return
	}
	c.srs = append(c.srs, mergeRTCPSR{channel: f.Channel, packets: binary.BigEndian.Uint32(d[20:]), octets: binary.BigEndian.Uint32(d[24:]), seen: c.rtp[f.Channel-1]})
	c.tokens = append(c.tokens, fmt.Sprintf("S%d", f.Channel))
}

// mergeRTCPRead 在 window 内持续读帧，读超时只是没有数据，继续读；其他错误才中止。
func mergeRTCPRead(p *rtspwire.Player, window time.Duration) (*mergeRTCPCapture, error) {
	c := &mergeRTCPCapture{rtp: map[int]int{}}
	start := time.Now()
	for time.Since(start) < window {
		f, err := p.ReadFrame(time.Second)
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			continue
		}
		if err != nil {
			return nil, err
		}
		c.add(f)
	}
	return c, nil
}

// doc 汇总成不含时间的结论：开头帧的形状、各通道第一个发送报告的包数和字节数、报告个数，
// 以及每个报告的包数是否都等于它之前已收到的 RTP 包数加一（官方在报告里算上了即将发出的这一包）。
func (c *mergeRTCPCapture) doc() map[string]any {
	first := map[string]string{}
	related := true
	for _, sr := range c.srs {
		key := fmt.Sprintf("ch%d", sr.channel)
		if _, ok := first[key]; !ok {
			first[key] = fmt.Sprintf("packets=%d octets=%d", sr.packets, sr.octets)
		}
		if int(sr.packets) != sr.seen+1 {
			related = false
		}
	}
	return map[string]any{
		"head":         strings.Join(c.tokens[:min(mergeRTCPHead, len(c.tokens))], " "),
		"first_sr":     first,
		"sr_count":     len(c.srs),
		"sr_packets_1": related,
	}
}

// mergeRTCPObserve 推带音频的流，让一个 TCP 观众用 RTP 加 RTCP 交织通道播放 mergeRTCPWatch 时长，返回收到的帧统计。
func mergeRTCPObserve(t *testing.T, srv harness.Server) (any, error) {
	ctx, cancel := context.WithTimeout(t.Context(), mergeRTCPPush+rtspMergeDeadline)
	defer cancel()
	_, _, done, err := rtspMergeStartPush(ctx, srv, mergeRTCPPush, true)
	if err != nil {
		return nil, err
	}
	defer func() {
		cancel()
		<-done
	}()
	if err := rtspMergeWaitOnline(ctx, srv); err != nil {
		return nil, err
	}
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	p, err := rtspwire.NewPlayer(addr, "rtsp://"+addr+"/live/"+rtspMergeStream)
	if err != nil {
		return nil, err
	}
	defer p.Close() // 尽力清理：观察结束关闭观众
	if err := mergeStallHandshake(p); err != nil {
		return nil, err
	}
	c, err := mergeRTCPRead(p, mergeRTCPWatch)
	if err != nil {
		return nil, err
	}
	return c.doc(), nil
}

// TestRTSPMergeRTCP 核对合并写对 RTCP 发送报告的影响：TCP 观众在不合并和 100ms 合并下，
// 开头帧的排列、第一个发送报告的包数与字节数、报告个数、报告里的包数与已收 RTP 数的关系都和官方版一致。
func TestRTSPMergeRTCP(t *testing.T) {
	for _, merge := range []string{"0", "100"} {
		t.Run("merge"+merge, func(t *testing.T) {
			t.Parallel()
			cfg := []harness.ConfigOverlay{hlsOverlay("general", "mergeWriteMS", merge)}
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "RTCP 发送报告对照", Start: harness.StartOptions{ExtraOverlays: cfg}})
			c.Doc("发送报告", func(srv harness.Server) (any, error) {
				return mergeRTCPObserve(t, srv)
			})
		})
	}
}
