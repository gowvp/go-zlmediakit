package rtsp

import (
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
)

const (
	// rtspClock 是 RTSP 绝对时间范围的 UTC 格式。
	rtspClock = "20060102T150405Z"
	// 播放中独立发出的控制要和库从 1 开始的会话序号分开，避免误配应答。
	controlSequenceBase = 1 << 30
)

// clientControl 每次连接独占命令和时钟，重连时不带入上一条流的播放位置。
type clientControl struct {
	client   *gortsplib.Client
	mu       sync.Mutex
	paused   bool
	duration uint64
	clock    time.Time
	end      string
	progress atomic.Uint32
	play     atomic.Pointer[base.Request]
	resume   atomic.Pointer[base.Header]
	seq      uint32
}

// playerRequest 保留握手的会话和鉴权头，播放中的跳转沿用同一个 PLAY 地址。
func (c *clientControl) playerRequest(req *base.Request) {
	switch req.Method {
	case base.Setup:
		h := req.Header["Transport"]
		if len(h) > 0 && !strings.Contains(h[0], "mode=") {
			h[0] += `;mode="PLAY"`
		}
	case base.Play:
		delete(req.Header, "Range")
		c.play.Store(&base.Request{Method: base.Play, URL: req.URL, Header: maps.Clone(req.Header)})
		if extra := c.resume.Load(); extra != nil {
			maps.Copy(req.Header, *extra)
		}
	}
}

// parseRange 从 SDP 的会话段取得录像范围，直播没有结束时间时不限制 NPT。
func (c *clientControl) parseRange(raw string) {
	kind, bounds, ok := strings.Cut(raw, "=")
	if !ok {
		return
	}
	start, end, ok := strings.Cut(bounds, "-")
	if !ok {
		return
	}
	if kind == "clock" {
		if ts, err := time.Parse(rtspClock, start); err == nil {
			c.clock, c.end = ts, end
		}
		return
	}
	if start == "now" {
		start = "0"
	}
	from, err := strconv.ParseFloat(start, 32)
	if err != nil {
		return
	}
	to, err := strconv.ParseFloat(end, 32)
	if err == nil && to > from {
		c.duration = uint64((to - from) * 1000)
	}
}

// seekHeader 将时间转成录像声明的格式，NPT 始终保留官方客户端的两位小数。
func (c *clientControl) seekHeader(ms uint64) base.Header {
	if c.duration > 0 {
		ms = min(ms, c.duration)
	}
	value := fmt.Sprintf("npt=%.2f-", float64(ms)/1000)
	if !c.clock.IsZero() {
		value = "clock=" + c.clock.Add(time.Duration(ms/1000)*time.Second).Format(rtspClock) + "-" + c.end
	}
	return base.Header{"Range": {value}}
}

// Pause 用库的暂停状态停掉无媒体超时；直播源明确拒绝暂停时仍继续收流。
func (p *Puller) Pause(paused bool) error {
	c := p.control.Load()
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !paused {
		return c.playWith(c.seekHeader(uint64(c.progress.Load())))
	}
	if c.paused {
		return nil
	}
	if _, err := c.client.Pause(); err != nil {
		var status liberrors.ErrClientBadStatusCode
		if errors.As(err, &status) {
			return nil
		}
		return err
	}
	c.paused = true
	return nil
}

// SeekTo 接收接口传来的秒数，在建立连接时取得的录像范围内跳转。
func (p *Puller) SeekTo(seconds uint32) error {
	c := p.control.Load()
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.playWith(c.seekHeader(uint64(seconds) * 1000))
}

// SetSpeed 将速率交给上游控制收包节奏，保持媒体时间戳不变。
func (p *Puller) SetSpeed(speed float64) error {
	c := p.control.Load()
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.playWith(base.Header{"Scale": {strconv.FormatFloat(speed, 'g', 6, 32)}})
}

// playWith 暂停状态由库重启收包。播放中库不允许重复 Play，直接向同一连接写一个完整请求，
// 响应由库的读循环接收。额外命令使用独立序号区间，避免被误当成保活或暂停的应答。
func (c *clientControl) playWith(header base.Header) error {
	if c.paused {
		c.resume.Store(&header)
		defer c.resume.Store(nil)
		if _, err := c.client.Play(nil); err != nil {
			return err
		}
		c.paused = false
		return nil
	}
	req := *c.play.Load()
	req.Header = maps.Clone(req.Header)
	maps.Copy(req.Header, header)
	return c.sendControl(req)
}

// sendControl 复用当前会话发出库不会代发的控制命令，用单独的序号避免串到其他请求。
func (c *clientControl) sendControl(req base.Request) error {
	conn := c.client.NetConn()
	if conn == nil {
		return errors.New("rtsp: not playing")
	}
	c.seq++
	req.Header["CSeq"] = base.HeaderValue{strconv.FormatUint(uint64(c.seq)+controlSequenceBase, 10)}
	data, err := req.Marshal()
	if err != nil {
		return err
	}
	if err := conn.SetWriteDeadline(time.Now().Add(clientTimeout)); err != nil {
		return err
	}
	_, err = conn.Write(data)
	return err
}
