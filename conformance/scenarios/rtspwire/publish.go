package rtspwire

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	// stepTimeout 是等每一步响应的最长时间。
	stepTimeout = 5 * time.Second
	// rtpHeaderLen 是 RTP 固定头长度。
	rtpHeaderLen = 12
)

// Step 是推流流程里一步的结果：方法、状态码和状态文字。读响应失败时 Status 为 0，Reason 写错误原因。
type Step struct {
	Method string `json:"method"`
	Status int    `json:"status"`
	Reason string `json:"reason"`
}

// Publisher 按 ANNOUNCE、SETUP（每个 m 段一次）、RECORD 的顺序向服务端推流，保持连接，直到调用 Close。
type Publisher struct {
	c       *Client
	url     string
	session string
	cseq    int
	// Steps 是已经执行的各步结果，按执行顺序排列。
	Steps []Step
	// firstChannel 是第一个 SETUP 成功的轨道的 RTP 交织通道号，-1 表示没有。
	firstChannel int
	firstPT      int
}

// NewPublisher 连接 addr，准备向 url 推流。
func NewPublisher(addr, url string) (*Publisher, error) {
	c, err := Dial(addr)
	if err != nil {
		return nil, err
	}
	return &Publisher{c: c, url: url, firstChannel: -1}, nil
}

// Close 关闭连接。
func (p *Publisher) Close() error { return p.c.Close() }

// Conn 返回底层连接，让测试在握手之后继续手工收发原始字节。
func (p *Publisher) Conn() *Client { return p.c }

// do 发一个请求，读响应，记录一步；响应带 Session 头时记住它（后面的请求要带上，服务端按它找会话）。
func (p *Publisher) do(method, url string, headers [][2]string, body string) *Response {
	p.cseq++
	if p.session != "" {
		headers = append(headers, [2]string{"Session", p.session})
	}
	step := Step{Method: method}
	var resp *Response
	if err := p.c.Write(Request(method, url, p.cseq, headers, body)); err != nil {
		step.Reason = err.Error()
	} else if r, err := p.c.ReadResponse(stepTimeout); err != nil {
		step.Reason = describeReadError(err)
	} else {
		resp, step.Status, step.Reason = r, r.Status, r.Reason
		if v, ok := r.Header("Session"); ok && p.session == "" {
			p.session, _, _ = strings.Cut(v, ";")
		}
	}
	p.Steps = append(p.Steps, step)
	return resp
}

// describeReadError 把读响应的错误归成稳定的文字：对端关闭写 closed，超时写 timeout，其他原样。
func describeReadError(err error) string {
	switch {
	case strings.Contains(err.Error(), "EOF"), strings.Contains(err.Error(), "reset by peer"):
		return "closed"
	case strings.Contains(err.Error(), "timeout"):
		return "timeout"
	}
	return err.Error()
}

// Announce 发 ANNOUNCE，返回是否 200。
func (p *Publisher) Announce(sdp string) bool {
	r := p.do("ANNOUNCE", p.url, [][2]string{{"Content-Type", "application/sdp"}}, sdp)
	return r != nil && r.Status == 200
}

// SetupAll 对 SDP 里的每个 m 段各发一次 SETUP（TCP 交织，通道依次是 0-1、2-3……），返回成功的次数。
func (p *Publisher) SetupAll(sdp string) int {
	ok := 0
	for i, m := range splitMedia(sdp) {
		ch := 2 * i
		tr := fmt.Sprintf("RTP/AVP/TCP;unicast;interleaved=%d-%d;mode=record", ch, ch+1)
		r := p.do("SETUP", m.setupURL(p.url, i), [][2]string{{"Transport", tr}}, "")
		if r != nil && r.Status == 200 {
			ok++
			if p.firstChannel < 0 {
				p.firstChannel, p.firstPT = ch, m.pt
			}
		}
	}
	return ok
}

// Record 发 RECORD，返回是否 200。
func (p *Publisher) Record() bool {
	r := p.do("RECORD", p.url, [][2]string{{"Range", "npt=0.000-"}}, "")
	return r != nil && r.Status == 200
}

// SendProbeRTP 在第一个 SETUP 成功的轨道通道上发一个最小的 RTP 包，让服务端把流登记出来
// （官方版要收到第一个 RTP 包才创建环形缓存并注册媒体源）。没有成功的 SETUP 时什么都不发。
func (p *Publisher) SendProbeRTP() error {
	if p.firstChannel < 0 {
		return nil
	}
	pkt := make([]byte, 0, 4+rtpHeaderLen+1)
	n := rtpHeaderLen + 1
	pkt = append(pkt, '$', byte(p.firstChannel), byte(n>>8), byte(n))
	pkt = append(pkt, 0x80, byte(p.firstPT&0x7F), 0, 1, 0, 0, 0, 0, 0x12, 0x34, 0x56, 0x78, 0x00)
	return p.c.Write(pkt)
}

// SendInterleaved 在 TCP 交织通道 ch 上原样发一个 RTP 包（rtp 不含 4 字节交织前缀），
// 用来向服务端送构造好的、带丢包或畸形内容的 RTP 流。
func (p *Publisher) SendInterleaved(ch int, rtp []byte) error {
	pkt := make([]byte, 0, 4+len(rtp))
	pkt = append(pkt, '$', byte(ch), byte(len(rtp)>>8), byte(len(rtp)))
	return p.c.Write(append(pkt, rtp...))
}

// media 是 SDP 里的一个 m 段中本测试关心的部分。
type media struct {
	control string
	pt      int
}

// splitMedia 按行切出各个 m 段的 control 和第一个负载类型。只做测试流程需要的最粗的扫描，不模仿官方的解析。
func splitMedia(sdp string) []media {
	var out []media
	for _, line := range strings.Split(sdp, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "m="):
			out = append(out, media{pt: firstPT(line)})
		case strings.HasPrefix(strings.ToLower(line), "a=control:") && len(out) > 0:
			out[len(out)-1].control = line[len("a=control:"):]
		}
	}
	return out
}

// firstPT 取 m 行里第一个负载类型，取不到返回 0。
func firstPT(mLine string) int {
	f := strings.Fields(mLine)
	if len(f) < 4 {
		return 0
	}
	n, err := strconv.Atoi(f[3])
	if err != nil {
		return 0
	}
	return n
}

// setupURL 返回这个 m 段 SETUP 用的地址：control 是绝对地址就原样用；是相对地址就接在流地址后面；
// 没有 control 时用 streamid=<序号>（ffmpeg 推流时的写法）。
func (m media) setupURL(base string, idx int) string {
	switch {
	case strings.HasPrefix(m.control, "rtsp://"):
		return m.control
	case m.control == "" || m.control == "*":
		return fmt.Sprintf("%s/streamid=%d", base, idx)
	}
	return base + "/" + m.control
}
