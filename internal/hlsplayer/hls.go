package hlsplayer

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/httpclient"
	"github.com/gowvp/go-zlmediakit/internal/netx"
	"github.com/gowvp/go-zlmediakit/internal/proxy"
)

const (
	// 上游按切片时长的 2 至 5 倍调整下载超时。
	minTimeoutMultiple = 2
	maxTimeoutMultiple = 5
	// 上游限制连续的索引和切片失败次数，首次索引失败直接返回。
	maxTryFetchIndexTimes = 5
	maxSegmentFailCount   = 10
	retryIndexDelay       = 300 * time.Millisecond
	// 限制主列表嵌套，防止重定向回自己时无限访问源站。
	maxVariantDepth = 8
	// 上游预取下一片，短片也留出一次事件循环的时间。
	segmentLead     = 500 * time.Millisecond
	minSegmentDelay = 10 * time.Millisecond
)

// HLSPuller 的状态由 Run 独占，重连时代理工厂会分配新实例。
type HLSPuller struct {
	trafficSink proxy.MediaSink

	URL             string
	Client          *httpclient.Client
	playURL         string
	playlist        *Playlist
	playlistChanged bool
	waitIndex       time.Time
	nextIndex       time.Time
	segQueue        []Segment
	seen            map[string]bool
	seenOrder       []string
	failCount       int
	timeoutMultiple int
	tryFetchIndex   int
}

// NewHLSPuller 让索引与切片复用同一客户端，避免每片重新建立连接。
func NewHLSPuller(rawURL string, c *httpclient.Client) *HLSPuller {
	if c == nil {
		c = httpclient.New()
	}
	return &HLSPuller{URL: rawURL, playURL: rawURL, Client: c, seen: make(map[string]bool), timeoutMultiple: minTimeoutMultiple}
}

// Run 根据索引的下次刷新时间和片段播放进度取流，避免队列里有片段时停止刷新。
func (p *HLSPuller) Run(ctx context.Context, sink proxy.MediaSink) error {
	p.trafficSink = sink
	defer func() { p.trafficSink = nil }()
	dec := newTSToSink(sink)
	for ctx.Err() == nil {
		if p.playlist == nil || p.playlist.Live && !time.Now().Before(p.nextIndex) {
			if err := p.refresh(ctx); err != nil {
				return err
			}
		}
		if len(p.segQueue) == 0 {
			if !p.playlist.Live {
				return nil
			}
			if err := wait(ctx, time.Until(p.nextIndex)); err != nil {
				return err
			}
			continue
		}
		seg := p.segQueue[0]
		p.segQueue = p.segQueue[1:]
		if seg.Discontinuity {
			dec.reset()
		}
		stop, err := p.fetchSegment(ctx, dec, seg)
		if err != nil {
			return err
		}
		if stop {
			return errSegmentLimit
		}
	}
	return ctx.Err()
}

// refresh 首次成功后容忍直播索引短暂失败，队列仍有切片时优先继续播放。
func (p *HLSPuller) refresh(ctx context.Context) error {
	if err := p.fetchIndex(ctx); err != nil {
		if p.playlist == nil || !p.playlist.Live || len(p.segQueue) == 0 && p.tryFetchIndex >= maxTryFetchIndexTimes {
			return err
		}
		p.tryFetchIndex++
		p.nextIndex = time.Now().Add(retryIndexDelay)
		return nil
	}
	if len(p.segQueue) > 0 {
		p.tryFetchIndex = 0
	}
	p.nextIndex = time.Now().Add(time.Duration(p.playlistDelay() * float64(time.Second)))
	return nil
}

// fetchIndex 主列表选择带宽最高的子流，每次使用最终响应地址解析相对链接。
func (p *HLSPuller) fetchIndex(ctx context.Context) error {
	for range maxVariantDepth {
		resp, err := p.Client.Do(ctx, p.playURL, httpclient.Options{})
		if err != nil {
			return err
		}
		if resp.Status != http.StatusOK && resp.Status != http.StatusPartialContent {
			return errHTTPStatus(resp.Status)
		}
		proxy.CountPullBody(p.trafficSink, len(resp.Body))
		pl, err := ParseM3U8(resp.URL, string(resp.Body))
		if err != nil {
			return err
		}
		p.playURL = resp.URL
		if !pl.Inner {
			return p.enqueue(pl)
		}
		p.playURL = pl.Variants[len(pl.Variants)-1].URL
	}
	return errors.New("子播放列表嵌套过深")
}

// enqueue 只消费新序列里的新片段，缓存保留两个窗口以限制长时间直播的内存占用。
func (p *HLSPuller) enqueue(pl *Playlist) error {
	p.playlistChanged = p.playlist == nil || p.playlist.Sequence != pl.Sequence
	p.playlist = pl
	if !p.playlistChanged {
		if pl.Live && pl.Sequence > 0 && len(p.segQueue) == 0 && time.Since(p.waitIndex) > time.Duration(pl.TargetDur)*5*time.Second {
			p.waitIndex = time.Now()
			return errors.New("Fetch new ts list from m3u8 timeout")
		}
		return nil
	}
	p.waitIndex = time.Now()
	for _, seg := range pl.Segments {
		if !p.seen[seg.URL] {
			p.seen[seg.URL] = true
			p.seenOrder = append(p.seenOrder, seg.URL)
			p.segQueue = append(p.segQueue, seg)
		}
	}
	for len(p.seenOrder) > 2*len(pl.Segments) {
		delete(p.seen, p.seenOrder[0])
		p.seenOrder = p.seenOrder[1:]
	}
	return nil
}

// playlistDelay 返回秒数，按上游规则区分直播有更新、无更新和点播。
func (p *HLSPuller) playlistDelay() float64 {
	pl := p.playlist
	if pl.TargetDur <= 0 {
		return 1
	}
	if !pl.Live {
		return max(1, pl.TotalDuration/2)
	}
	if p.playlistChanged {
		return float64(pl.TargetDur)
	}
	return float64(pl.TargetDur) / 2
}

// fetchSegment 下载错误仍然节流，写入失败应立即交回代理，不能当作源站异常重试。
func (p *HLSPuller) fetchSegment(ctx context.Context, dec *tsToSink, seg Segment) (bool, error) {
	start := time.Now()
	duration := time.Duration(seg.Duration * float64(time.Second))
	timeout := time.Duration(p.timeoutMultiple) * duration
	resp, err := p.Client.Do(ctx, seg.URL, httpclient.Options{CompleteTimeout: timeout})
	if err == nil {
		if resp.Status == http.StatusOK || resp.Status == http.StatusPartialContent {
			proxy.CountPullBody(p.trafficSink, len(resp.Body))
			err = dec.feed(resp.Body)
		} else {
			err = errHTTPStatus(resp.Status)
		}
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if dec.writeErr != nil {
		return false, dec.writeErr
	}
	if err == nil {
		p.failCount = 0
	} else {
		if httpclient.ErrCode(err) == netx.SockTimeout {
			p.timeoutMultiple = min(maxTimeoutMultiple, p.timeoutMultiple+1)
		} else {
			p.timeoutMultiple = max(minTimeoutMultiple, p.timeoutMultiple-1)
		}
		if p.bumpSegFail() {
			return true, nil
		}
	}
	delay := duration - segmentLead - time.Since(start)
	if delay > 2*time.Second {
		delay -= time.Second
	} else if delay <= 0 {
		delay = minSegmentDelay
	}
	return false, wait(ctx, delay)
}

// wait 支持取消，让删除代理不必等完整的一个切片。
func wait(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// bumpSegFail 在连续失败超过官方上限时终止本次拉流。
func (p *HLSPuller) bumpSegFail() bool { p.failCount++; return p.failCount > maxSegmentFailCount }

// errHTTPStatus 把源站状态码保留到代理返回的错误中。
func errHTTPStatus(code int) error { return errors.New("bad http status code:" + strconv.Itoa(code)) }
