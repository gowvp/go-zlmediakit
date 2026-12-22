package rtspwire

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

const (
	// playReadTimeout 是等一个 RTSP 响应的最长时间。
	playReadTimeout = 20 * time.Second
	// interleavedMagic 是 TCP 交织帧的起始字节。
	interleavedMagic = '$'
	// maxInterleavedLen 是交织帧长度字段的上限（两字节，天然不超过 65535）。
	maxInterleavedLen = 65535
)

// RTPFrame 是从 TCP 交织通道读到的一个包：通道号和负载（RTP 或 RTCP 报文）。
type RTPFrame struct {
	Channel int
	Data    []byte
}

// Player 是一条 RTSP 拉流连接：DESCRIBE、逐轨 SETUP（TCP 交织）、PLAY 之后读交织包。
type Player struct {
	c    *Client
	url  string
	cseq int
	// session 是 SETUP 响应里的 Session 头（已去掉 ;timeout 之类参数）。
	session string
}

// NewPlayer 连接 addr 并准备拉 url。
func NewPlayer(addr, url string) (*Player, error) {
	c, err := Dial(addr)
	if err != nil {
		return nil, err
	}
	return &Player{c: c, url: url}, nil
}

// Close 关闭连接。
func (p *Player) Close() error { return p.c.Close() }

// SetReadBuffer 缩小拉流连接的内核接收缓冲，在 PLAY 之前调用，让不读数据的观众尽快顶满服务端的发送缓冲。
func (p *Player) SetReadBuffer(n int) error { return p.c.SetReadBuffer(n) }

// do 发一个请求并读响应，状态码不是 200 时返回带响应内容的错误。
func (p *Player) do(method, url string, headers [][2]string) (*Response, error) {
	p.cseq++
	if p.session != "" {
		headers = append(headers, [2]string{"Session", p.session})
	}
	if err := p.c.Write(Request(method, url, p.cseq, headers, "")); err != nil {
		return nil, err
	}
	resp, err := p.c.ReadResponse(playReadTimeout)
	if err != nil {
		return nil, fmt.Errorf("%s 读响应失败: %w", method, err)
	}
	if resp.Status != 200 {
		return resp, fmt.Errorf("%s 返回 %d %s", method, resp.Status, resp.Reason)
	}
	return resp, nil
}

// Describe 发 DESCRIBE 并返回 SDP 正文和 Content-Base（没有则用请求地址）。
func (p *Player) Describe() (sdp, base string, err error) {
	resp, err := p.do("DESCRIBE", p.url, [][2]string{{"Accept", "application/sdp"}})
	if err != nil {
		return "", "", err
	}
	base = p.url
	if v, ok := resp.Header("Content-Base"); ok {
		base = v
	}
	return resp.Body, base, nil
}

// Setup 用 TCP 交织方式建立一条轨道，请求 rtpCh 作为 RTP 通道号（RTCP 用下一个），
// 返回服务端实际回复的 RTP 通道号：官方版会按自己的轨道序号分配，不一定等于请求值。
func (p *Player) Setup(trackURL string, rtpCh int) (int, error) {
	tr := fmt.Sprintf("RTP/AVP/TCP;unicast;interleaved=%d-%d", rtpCh, rtpCh+1)
	resp, err := p.do("SETUP", trackURL, [][2]string{{"Transport", tr}})
	if err != nil {
		return 0, err
	}
	if v, ok := resp.Header("Session"); ok {
		p.session, _, _ = strings.Cut(v, ";")
	}
	return interleavedChannel(resp)
}

// interleavedChannel 从 SETUP 响应的 Transport 头里取 interleaved=a-b 的 a。
func interleavedChannel(resp *Response) (int, error) {
	v, ok := resp.Header("Transport")
	if !ok {
		return 0, errors.New("rtspwire: SETUP 响应没有 Transport 头")
	}
	for part := range strings.SplitSeq(v, ";") {
		if rest, found := strings.CutPrefix(strings.TrimSpace(part), "interleaved="); found {
			a, _, _ := strings.Cut(rest, "-")
			return strconv.Atoi(a)
		}
	}
	return 0, errors.New("rtspwire: Transport 头里没有 interleaved")
}

// Play 发 PLAY，之后用 ReadFrame 读交织包。
func (p *Player) Play(base string) error {
	_, err := p.do("PLAY", base, [][2]string{{"Range", "npt=0.000-"}})
	return err
}

// ReadFrame 在 timeout 内读一个交织帧；超时返回的错误满足 net.Error 的 Timeout()，对端关闭返回 io.EOF。
func (p *Player) ReadFrame(timeout time.Duration) (RTPFrame, error) {
	return p.c.ReadFrame(timeout)
}

// ReadControl 跳过请求前已经发出的交织包，保证连续 PLAY 和 PAUSE 读到对应的控制响应。
func (c *Client) ReadControl(timeout time.Duration) (*Response, error) {
	deadline := time.Now().Add(timeout)
	if err := c.conn.SetReadDeadline(deadline); err != nil {
		return nil, err
	}
	for {
		h, err := c.r.Peek(1)
		if err != nil {
			return nil, err
		}
		if h[0] != interleavedMagic {
			return c.ReadResponse(time.Until(deadline))
		}
		if _, err := c.ReadFrame(time.Until(deadline)); err != nil {
			return nil, err
		}
	}
}

// ReadFrame 让自定义控制请求也能复用播放器的交织包分帧检查。
func (c *Client) ReadFrame(timeout time.Duration) (RTPFrame, error) {
	if err := c.conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		return RTPFrame{}, err
	}
	var hdr [4]byte
	if _, err := io.ReadFull(c.r, hdr[:]); err != nil {
		return RTPFrame{}, err
	}
	if hdr[0] != interleavedMagic {
		return RTPFrame{}, errors.New("rtspwire: 交织帧起始字节不是 $")
	}
	n := int(hdr[2])<<8 | int(hdr[3])
	if n > maxInterleavedLen {
		return RTPFrame{}, errors.New("rtspwire: 交织帧过长")
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(c.r, data); err != nil {
		return RTPFrame{}, err
	}
	return RTPFrame{Channel: int(hdr[1]), Data: data}, nil
}

// SetupUDP 记录服务端分配的会话，让后续 PLAY 和 TCP 播放走相同的控制流程。
func (p *Player) SetupUDP(trackURL string, port int) error {
	tr := fmt.Sprintf("RTP/AVP;unicast;client_port=%d-%d", port, port+1)
	resp, err := p.do("SETUP", trackURL, [][2]string{{"Transport", tr}})
	if err != nil {
		return err
	}
	if v, ok := resp.Header("Session"); ok {
		p.session, _, _ = strings.Cut(v, ";")
	}
	return nil
}
