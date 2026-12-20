package webrtc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/pion/sdp/v3"
)

const (
	// iceBase 和 iceStep 对应官方候选优先级，同一地址的 TCP 比 UDP 低 5，优先 TCP 时反过来。
	iceBase   = 100
	iceStep   = 10
	tcpOffset = 5
	// 请求显式指定候选时，首选传输固定为 120，另一种为 100。
	requestedPriority = 120
	// foundationSeed 和 foundationMix 与官方版 Linux 镜像用于候选标识的 libstdc++ 字符串散列一致。
	foundationSeed uint64 = 0xc70f6907
	foundationMix  uint64 = 0xc6a4a7935bd1e995
)

// renderAnswer 逐段使用实际协商出的连接参数，保留 offer 的会话号、媒体顺序和 BUNDLE 编号。
// 允许超长：按 SDP 要求在同一轮循环里写出媒体、分层和候选信息，保证顺序一致。
func renderAnswer(offer, local *sdp.SessionDescription, plans []*playTrack, ip string, cfg Settings) (string, string, error) {
	if len(local.MediaDescriptions) != len(plans) || len(plans) == 0 {
		return "", "", errors.New(noActiveMedia)
	}
	addresses := cfg.ResolveExternIPs()
	if len(addresses) > 0 {
		ip = addresses[0]
	}
	var b strings.Builder
	family := sessionHeader(&b, offer, ip)
	fingerprint, hasFP := local.Attribute("fingerprint")
	id, hasID := local.MediaDescriptions[0].Attribute("ice-ufrag")
	if !hasID || !hasFP || id == "" || fingerprint == "" {
		return "", "", errors.New(invalidOrigin)
	}
	port := cfg.Port
	if port == 0 {
		port = cfg.TCPPort
	}
	addr := fmt.Sprintf("%d IN %s %s", port, family, ip)
	for i, tr := range plans {
		md := offer.MediaDescriptions[i]
		formats, attributes := tr.formats(md, cfg)
		fmt.Fprintf(&b, "m=%s %d %s %s\r\nc=IN %s %s\r\na=rtcp:%s\r\n", md.MediaName.Media, port, strings.Join(md.MediaName.Protos, "/"), formats, family, ip, addr)
		tr.describe(&b, md, local.MediaDescriptions[i], fingerprint, cfg.RembBitRate == 0)
		if md.MediaName.Media == "application" {
			if sctp, ok := local.MediaDescriptions[i].Attribute("sctp-port"); ok {
				fmt.Fprintf(&b, "a=sctp-port:%s\r\n", sctp)
			}
			candidates(&b, ip, cfg)
			continue
		}
		b.WriteString(attributes)
		if !tr.inbound {
			tr.identifiers(&b, i)
		} else if len(tr.rids) > 0 {
			fmt.Fprintf(&b, "a=simulcast:recv %s\r\n", strings.Join(tr.rids, ";"))
			for _, rid := range tr.rids {
				fmt.Fprintf(&b, "a=rid:%s recv\r\n", rid)
			}
		}
		candidates(&b, ip, cfg)
	}
	return id, b.String(), nil
}

// describe 只公布官方支持的扩展，音视频共用同一个 ICE 传输和证书。
func (tr *playTrack) describe(b *strings.Builder, md, local *sdp.MediaDescription, fingerprint string, twcc bool) {
	for _, key := range []string{"ice-ufrag", "ice-pwd"} {
		if v, ok := local.Attribute(key); ok {
			fmt.Fprintf(b, "a=%s:%s\r\n", key, v)
		}
	}
	if v, ok := md.Attribute("ice-options"); ok {
		fmt.Fprintf(b, "a=ice-options:%s\r\n", v)
	}
	mid, hasMid := md.Attribute("mid")
	setup, hasRole := local.Attribute("setup")
	if !hasMid || !hasRole {
		return
	}
	fmt.Fprintf(b, "a=fingerprint:%s\r\na=setup:%s\r\na=mid:%s\r\na=ice-lite\r\n", fingerprint, setup, mid)
	if md.MediaName.Media == "application" {
		return
	}
	for _, a := range md.Attributes {
		if a.Key != "extmap" {
			continue
		}
		_, uri, _ := strings.Cut(a.Value, " ")
		if !twcc && strings.Contains(uri, "transport-wide-cc") {
			continue
		}
		if strings.Contains(uri, "video-orientation") || strings.Contains(uri, "dependency-descriptor") || strings.Contains(uri, "capture-time") || strings.Contains(uri, "frame-marking") || strings.Contains(uri, "layers-allocation") {
			continue
		}
		fmt.Fprintf(b, "a=%s\r\n", a.String())
	}
	fmt.Fprintf(b, "a=%s\r\n", tr.direction())
	b.WriteString("a=rtcp-mux\r\n")
}

// direction 按协商结果公布收发方向，只有对讲话筒允许在同一媒体段收发。
func (tr *playTrack) direction() string {
	switch {
	case !tr.active:
		return "inactive"
	case tr.duplex:
		return "sendrecv"
	case tr.inbound:
		return "recvonly"
	default:
		return "sendonly"
	}
}

// formats 只保留选中的主编码及关联的重传或冗余格式，反馈声明按官方顺序排列。
func (tr *playTrack) formats(md *sdp.MediaDescription, cfg Settings) (string, string) {
	if tr.plan.Name == "" {
		return strings.Join(md.MediaName.Formats, " "), ""
	}
	pt := strconv.Itoa(int(tr.plan.PayloadType))
	desc := tr.plan.Name + "/" + strconv.Itoa(int(tr.plan.ClockRate))
	if tr.plan.EncodingParameters == "" && (tr.plan.Name == "PCMA" || tr.plan.Name == "PCMU") {
		desc += "/1"
	}
	if tr.plan.EncodingParameters != "" {
		desc += "/" + tr.plan.EncodingParameters
	}
	var b strings.Builder
	fmt.Fprintf(&b, "a=rtpmap:%s %s\r\n", pt, desc)
	fb := slices.Clone(tr.plan.RTCPFeedback)
	slices.Sort(fb)
	for _, v := range slices.Compact(fb) {
		if v == "goog-remb" || v == "ccm fir" || v == "nack" || v == "nack pli" || (v == "transport-cc" && cfg.RembBitRate == 0) {
			fmt.Fprintf(&b, "a=rtcp-fb:%s %s\r\n", pt, v)
		}
	}
	if fmtp := tr.formatParams(md, cfg); fmtp != "" {
		fmt.Fprintf(&b, "a=fmtp:%s %s\r\n", pt, fmtp)
	}
	return associatedFormats(&b, md, pt), b.String()
}

// associatedFormats 保留和主编码有明确引用关系的重传和冗余编码。
func associatedFormats(b *strings.Builder, md *sdp.MediaDescription, pt string) string {
	assoc := pt
	for _, a := range md.Attributes {
		if a.Key != "fmtp" {
			continue
		}
		num, param, _ := strings.Cut(a.Value, " ")
		if param != "apt="+pt && param != pt+"/"+pt {
			continue
		}
		for _, v := range md.Attributes {
			if v.Key == "rtpmap" && strings.HasPrefix(v.Value, num+" ") {
				assoc += " " + num
				fmt.Fprintf(b, "a=%s\r\na=%s\r\n", v.String(), a.String())
			}
		}
	}
	return assoc
}

// formatParams 音频沿用源的实际 AAC 参数，即使该段因对端只提供 Opus 而停用也保留。
func (tr *playTrack) formatParams(md *sdp.MediaDescription, cfg Settings) string {
	if len(tr.aac) > 0 {
		return fmt.Sprintf("config=%x;indexdeltalength=3;indexlength=3;mode=AAC-hbr;profile-level-id=1;sizelength=13;streamtype=5", tr.aac)
	}
	if strings.EqualFold(tr.plan.Name, "H265") && !strings.Contains(tr.plan.Fmtp, "profile-id") {
		// 上游检查 profile-id 时会在原来的参数表里插入这个空键。
		if tr.plan.Fmtp == "" {
			return "profile-id"
		}
	}
	pt := strconv.Itoa(int(tr.plan.PayloadType))
	copyMD := *md
	copyMD.Attributes = slices.Clone(md.Attributes)
	copyMD.MediaName.Formats = []string{pt}
	Negotiator{Settings: cfg}.applyBitrateFMTP(&copyMD)
	for _, a := range copyMD.Attributes {
		if a.Key == "fmtp" && strings.HasPrefix(a.Value, pt+" ") {
			params := strings.Split(strings.TrimPrefix(a.Value, pt+" "), ";")
			slices.Sort(params)
			return strings.Join(params, ";")
		}
	}
	return ""
}

// identifiers 使用 pion 实际发出的 SSRC，保证浏览器按 SDP 正确关联媒体轨道。
func (tr *playTrack) identifiers(b *strings.Builder, i int) {
	main, rtx := uint32(4*i+2), uint32(0)
	if tr.active {
		enc := tr.sender.GetParameters().Encodings[0]
		main, rtx = uint32(enc.SSRC), uint32(enc.RTX.SSRC)
	}
	label := trackPrefix + strconv.Itoa(i)
	fmt.Fprintf(b, "a=msid:%s %s\r\n", streamID, label)
	for _, id := range []uint32{main, rtx} {
		if id == 0 {
			continue
		}
		fmt.Fprintf(b, "a=ssrc:%d cname:zlmediakit-cname\r\na=ssrc:%d msid:%s %s\r\na=ssrc:%d mslabel:%s\r\na=ssrc:%d label:%s\r\n", id, id, streamID, label, id, streamID, id, label)
	}
	if rtx != 0 {
		fmt.Fprintf(b, "a=ssrc-group:FID %d %d\r\n", main, rtx)
	}
}

// Offer 将原始信令参数与 SDP 一起传递，避免重新解析查询串时丢失同名请求头。
type Offer struct {
	SDP          string
	PreferredTCP string
	CandUDP      string
	CandTCP      string
	RembBitRate  string
}

// iceCandidate 描述单条对外公布的候选，地址和端口可以与服务的监听地址不同。
type iceCandidate struct {
	host      string
	port      uint16
	transport string
	priority  int
}

// applyOffer 在会话快照上应用覆盖。官方显式候选只参考请求里的传输偏好，默认候选才回退到配置。
func (s *Settings) applyOffer(o Offer) {
	prefer := config.Bool(o.PreferredTCP)
	if o.PreferredTCP != "" {
		s.PreferredTCP = prefer
	}
	// 官方以 size_t 读入，再存为 32 位整数，-1 表示读取全局配置。
	if rate := uint32(config.Uint64(o.RembBitRate)); o.RembBitRate != "" && rate != math.MaxUint32 {
		s.RembBitRate = uint64(rate)
	}
	udp, tcp := requestedPriority, iceBase
	if prefer {
		udp, tcp = tcp, udp
	}
	s.addCandidate(o.CandUDP, "udp", udp)
	s.addCandidate(o.CandTCP, "tcp", tcp)
}

// addCandidate 按官方 split 忽略空段，端口取 atoi 的低 16 位。禁止在地址里插入新的 SDP 行。
func (s *Settings) addCandidate(raw, transport string, priority int) {
	fields := strings.FieldsFunc(strings.TrimSpace(raw), func(r rune) bool { return r == ':' })
	if len(fields) != 2 || strings.ContainsAny(fields[0], "\r\n\x00") {
		return
	}
	// 端口为零时也会取代默认候选，写 SDP 时才略过这一行。
	s.candidates = append(s.candidates, iceCandidate{fields[0], uint16(config.Int64(fields[1])), transport, priority})
}

// write 将配置候选和单次指定的候选按相同规则写入 SDP，TCP 固定使用被动模式。
func (c iceCandidate) write(b *strings.Builder) {
	if c.port == 0 {
		return
	}
	suffix := ""
	if c.transport == "tcp" {
		suffix = " tcptype passive"
	}
	fmt.Fprintf(b, "a=candidate:%08x 1 %s %d %s %d typ host%s\r\n", foundation("host-"+c.host+"-"+c.transport), c.transport, c.priority, c.host, c.port, suffix)
}

// candidates 优先写请求候选，没有指定时按公网配置或本次 HTTP 连接的本地地址生成。
func candidates(b *strings.Builder, local string, cfg Settings) {
	if len(cfg.candidates) > 0 {
		for _, c := range cfg.candidates {
			c.write(b)
		}
		return
	}
	ips := cfg.ResolveExternIPs()
	priority := iceBase + iceStep*len(ips)
	if len(ips) == 0 {
		ips = []string{local}
		priority = iceBase + 2*iceStep
	}
	offset := -tcpOffset
	if cfg.PreferredTCP {
		offset = tcpOffset
	}
	for _, ip := range ips {
		if net.ParseIP(ip) == nil {
			continue
		}
		iceCandidate{ip, cfg.Port, "udp", priority}.write(b)
		iceCandidate{ip, cfg.TCPPort, "tcp", priority + offset}.write(b)
		priority -= iceStep
	}
}

// foundation 按官方 Linux 镜像的主机候选命名方式取散列低 32 位，只用于 SDP 文本对照。
func foundation(name string) uint32 {
	b := []byte(name)
	h := foundationSeed ^ (uint64(len(b)) * foundationMix)
	for len(b) >= 8 {
		k := binary.LittleEndian.Uint64(b) * foundationMix
		k = (k ^ (k >> 47)) * foundationMix
		h = (h ^ k) * foundationMix
		b = b[8:]
	}
	if len(b) > 0 {
		var tail [8]byte
		copy(tail[:], b)
		h = (h ^ binary.LittleEndian.Uint64(tail[:])) * foundationMix
	}
	h = (h ^ (h >> 47)) * foundationMix
	return uint32(h ^ (h >> 47))
}

// sessionHeader 按官方顺序保留浏览器声明的会话属性，只把地址换成公布给客户端的地址。
func sessionHeader(b *strings.Builder, offer *sdp.SessionDescription, ip string) string {
	origin := offer.Origin
	origin.UnicastAddress = ip
	origin.AddressType = "IP4"
	if strings.Contains(ip, ":") {
		origin.AddressType = "IP6"
	}
	fmt.Fprintf(b, "v=0\r\no=%s\r\ns=%s\r\nt=0 0\r\n", origin.String(), offer.SessionName)
	if group, ok := offer.Attribute("group"); ok {
		fmt.Fprintf(b, "a=group:%s\r\n", group)
	}
	if hasAttr(offer.Attributes, "extmap-allow-mixed") {
		b.WriteString("a=extmap-allow-mixed\r\n")
	}
	if msid, ok := offer.Attribute("msid-semantic"); ok {
		fmt.Fprintf(b, "a=msid-semantic: %s\r\n", strings.TrimSpace(msid))
	}
	b.WriteString("a=ice-lite\r\n")
	return origin.AddressType
}
