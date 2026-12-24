package rtspserver

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtp"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

// ErrNoRawTrack 表示上游 SDP 里没有可以直通的音视频轨道。
var ErrNoRawTrack = errors.New("rtspserver: SDP 里没有可用的音视频轨道")

// RawStream 是拉流代理和 WebRTC 推流直通用的 RTSP 输出：保存上游 SDP 里的轨道，原样接收上游的 RTP 包，
// 播放端从它的包环里取包，序号、时间戳、同步源和负载都和上游一致。
// 它复用推流源使用的播放描述，所以 DESCRIBE、SETUP、PLAY 走的是同一套服务端代码。
type RawStream struct {
	// Source 是要登记到全局媒体源表里的 rtsp 输出，来源由调用方设置。
	Source *media.Source
	// Merge 返回当前的合并写配置，设置后包先进合并写缓冲再成批进环；为空时每个包立即进环。
	// 要在第一次 Write 之前设置。
	Merge func() MergeConfig
	live  *live
}

// NewRawStream 按上游 DESCRIBE 返回的 SDP 创建直通输出。和官方版一样，只保留第一路音频和第一路视频，
// 没有任何可用轨道时返回 ErrNoRawTrack，由调用方决定是否继续只走转封装路径。
func NewRawStream(tuple media.MediaTuple, enableVhost bool, sdp string) (*RawStream, error) {
	tracks := rtsp.ParseSDP(sdp).AvailableTracks()
	if len(tracks) == 0 {
		return nil, ErrNoRawTrack
	}
	l := &live{tracks: tracks, sdp: rtsp.LiveSDP(tracks), packets: ring.New[*rtp.Packet](ring.DefaultMaxSize, ring.DefaultMaxGop, nil)}
	src := media.NewSource(media.SchemaRTSP, tuple, enableVhost, nil)
	src.SetAttachment(l)
	return &RawStream{Source: src, live: l}, nil
}

// Tracks 返回直通输出保留的轨道，调用方按负载类型找到每个包所属的轨道。
func (r *RawStream) Tracks() []*rtsp.SDPTrack { return r.live.tracks }

// Write 把一个上游 RTP 包写进播放环。key 表示它是新一组关键帧的开头，播放端接入时从这里开始重放。
// 同时更新最近一包（给 PLAY 的 RTP-Info 用）和这一路输出的字节统计。
func (r *RawStream) Write(p *rtp.Packet, key bool) {
	r.live.latest[p.Type].Store(p)
	r.Source.AddBytes(p.Type, uint64(len(p.RTP())))
	if r.Merge == nil {
		r.live.packets.Write(p, key)
		return
	}
	r.live.cache.writeTo(r.live.packets, p, key, r.Merge())
}

// UpdateSprop 把 base64 编码的 SPS+PPS 注入 RTSP SDP 的 H264 fmtp 行。
// 和官方版 H264Sdp 一致，让下游 ffmpeg 在 DESCRIBE 阶段就拿到 extradata，不必在 probing 时额外解码首帧。
// 只需调用一次；若 SDP 里已有 sprop-parameter-sets 或者找不到 H264 fmtp 行，不做任何修改。
func (r *RawStream) UpdateSprop(sps, pps []byte) {
	if len(sps) == 0 || len(pps) == 0 {
		return
	}
	old := r.live.SDP()
	if strings.Contains(old, "sprop-parameter-sets") {
		return
	}
	spropVal := base64.StdEncoding.EncodeToString(sps) + "," + base64.StdEncoding.EncodeToString(pps)
	var profileLevelID string
	if len(sps) >= 4 {
		profileLevelID = fmt.Sprintf("%02X%02X%02X", sps[1], sps[2], sps[3])
	}
	var updated strings.Builder
	for _, line := range strings.Split(old, "\r\n") {
		if strings.HasPrefix(line, "a=fmtp:") && strings.Contains(line, "packetization-mode") {
			if profileLevelID != "" && !strings.Contains(line, "profile-level-id") {
				line += "; profile-level-id=" + profileLevelID
			}
			line += "; sprop-parameter-sets=" + spropVal
		}
		updated.WriteString(line + "\r\n")
	}
	r.live.updateSDP(strings.TrimRight(updated.String(), "\r\n") + "\r\n")
}

// RawPacket 是一个带关键帧标记的 RTP 包，供 WriteGroup 批量写入。
type RawPacket struct {
	P   *rtp.Packet
	Key bool
}

// WriteGroup 把一组上游 RTP 包原子地写进播放环（单次加锁），确保它们在同一个合并写批次中，
// 不会被并发到来的音频包打断。典型用于 H264 的 SPS+PPS+IDR 访问单元。
func (r *RawStream) WriteGroup(group []RawPacket) {
	for _, pp := range group {
		r.live.latest[pp.P.Type].Store(pp.P)
		r.Source.AddBytes(pp.P.Type, uint64(len(pp.P.RTP())))
	}
	if r.Merge == nil {
		for _, pp := range group {
			r.live.packets.Write(pp.P, pp.Key)
		}
		return
	}
	r.live.cache.writeGroupTo(r.live.packets, group, r.Merge())
}

// Close 先发出合并写缓冲里剩下的包，再关闭播放环，正在播放的连接随之断开。
// 上游断开或代理被删除时调用，可以重复调用。
func (r *RawStream) Close() {
	r.live.cache.flushTo(r.live.packets)
	r.live.packets.Close()
}
