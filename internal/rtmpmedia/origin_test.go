package rtmpmedia

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hls"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// textAddr 是测试用的网络地址，直接用一段文字当地址，方便造出写法不对的地址。
type textAddr string

// Network 返回网络类型，测试里固定为 tcp。
func (textAddr) Network() string { return "tcp" }

// String 返回地址文字本身。
func (a textAddr) String() string { return string(a) }

// TestSockInfo 推流连接两端地址转成媒体源表里的连接信息：
// 任何一端缺失或写法不对时没有信息（nil），端口不是合法数字时端口取 0，IPv6 地址去掉方括号。
func TestSockInfo(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		remote string
		local  string
		want   *media.SockInfo
	}{
		{"正常地址", "10.0.0.2:50000", "10.0.0.1:1935", &media.SockInfo{PeerIP: "10.0.0.2", PeerPort: 50000, LocalIP: "10.0.0.1", LocalPort: 1935, Identifier: "7-23"}},
		{"IPv6 地址", "[::1]:50000", "[fe80::1]:1935", &media.SockInfo{PeerIP: "::1", PeerPort: 50000, LocalIP: "fe80::1", LocalPort: 1935, Identifier: "7-23"}},
		{"端口超过 65535 取 0", "10.0.0.2:70000", "10.0.0.1:1935", &media.SockInfo{PeerIP: "10.0.0.2", PeerPort: 0, LocalIP: "10.0.0.1", LocalPort: 1935, Identifier: "7-23"}},
		{"端口不是数字取 0", "10.0.0.2:abc", "10.0.0.1:-1", &media.SockInfo{PeerIP: "10.0.0.2", PeerPort: 0, LocalIP: "10.0.0.1", LocalPort: 0, Identifier: "7-23"}},
		{"对端地址没有端口", "10.0.0.2", "10.0.0.1:1935", nil},
		{"本端地址没有端口", "10.0.0.2:50000", "10.0.0.1", nil},
		{"对端地址是空串", "", "10.0.0.1:1935", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := sockInfo(rtmp.Peer{ID: "7-23", Remote: textAddr(tt.remote), Local: textAddr(tt.local)})
			if (got == nil) != (tt.want == nil) || (got != nil && *got != *tt.want) {
				t.Fatalf("得到 %+v，期望 %+v", got, tt.want)
			}
		})
	}
	if got := sockInfo(rtmp.Peer{Local: textAddr("10.0.0.1:1935")}); got != nil {
		t.Errorf("没有对端地址应返回 nil，得到 %+v", got)
	}
	if got := sockInfo(rtmp.Peer{Remote: textAddr("10.0.0.2:50000")}); got != nil {
		t.Errorf("没有本端地址应返回 nil，得到 %+v", got)
	}
}

// TestConvertsToOtherProtocols 推流选项里开了 HLS、HLS-fMP4、MP4、RTSP、TS、fMP4 任意一种就要继续解复用；
// 只开 RTMP、静音音频、续推时长这类和转协议无关的选项不算。
func TestConvertsToOtherProtocols(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opt  media.ProtocolOption
		want bool
	}{
		{"全部为空", media.ProtocolOption{}, false},
		{"只开 RTMP", media.ProtocolOption{EnableRTMP: true}, false},
		{"静音音频和续推不算", media.ProtocolOption{AddMuteAudio: true, ContinuePushMS: 5000, ModifyStamp: 1}, false},
		{"HLS", media.ProtocolOption{EnableHLS: true}, true},
		{"HLS-fMP4", media.ProtocolOption{EnableHLSFMP4: true}, true},
		{"MP4", media.ProtocolOption{EnableMP4: true}, true},
		{"RTSP", media.ProtocolOption{EnableRTSP: true}, true},
		{"TS", media.ProtocolOption{EnableTS: true}, true},
		{"fMP4", media.ProtocolOption{EnableFMP4: true}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := convertsToOtherProtocols(tt.opt); got != tt.want {
				t.Fatalf("得到 %v，期望 %v", got, tt.want)
			}
		})
	}
}

// TestStreamIsRecording 没接转协议器的直通流沿用初始 HLS 选项，未接入的 MP4 录制仍为假。
func TestStreamIsRecording(t *testing.T) {
	t.Parallel()
	on := &Stream{option: media.ProtocolOption{EnableHLS: true, EnableMP4: true}}
	off := &Stream{}
	if !on.IsRecording(media.RecordHLS) || off.IsRecording(media.RecordHLS) {
		t.Error("HLS 录制状态应等于 enable_hls 选项")
	}
	if on.IsRecording(media.RecordMP4) || off.IsRecording(media.RecordMP4) {
		t.Error("MP4 录制现在不做，应恒为假")
	}
}

// TestStreamDynamicRecording 复现 FFmpeg 拉流在 RTMP 登记后开启 HLS 的顺序，查询应随实际输出启停。
func TestStreamDynamicRecording(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	env := &hls.Env{
		Config: config.New(), Registry: media.NewRegistry(nil),
		AbsolutePath: func(rel, root string) string { return filepath.Join(dir, rel) },
	}
	src := media.NewSource(media.SchemaRTMP, media.MediaTuple{App: "live", Stream: "dynamic"}, false, nil)
	mux := media.NewMuxer(src.Tuple(), media.ProtocolOption{MaxTrack: 2}, map[media.OutputKind]media.OutputFactory{
		media.OutputHLS: env.Factory(),
	}, media.MuxerConfig{Sink: media.SinkConfig{WaitTrackReady: time.Second}}, media.MuxerEvents{})
	defer mux.Close()
	src.SetOrigin(&Stream{outputs: mux})
	if src.IsRecording(media.RecordHLS) {
		t.Fatal("未启用 HLS 却报告录制中")
	}
	for _, start := range []bool{true, false} {
		if !src.SetupRecord(media.OutputHLS, start, "", 0) || mux.IsRecording(media.OutputHLS) != start {
			t.Fatalf("HLS 输出没有按要求切换到 %v", start)
		}
		if got := src.IsRecording(media.RecordHLS); got != start {
			t.Fatalf("实际 HLS 输出=%v，RTMP 登记返回=%v", start, got)
		}
		if src.IsRecording(media.RecordMP4) {
			t.Fatal("没有 MP4 工厂，不应报告 MP4 录制中")
		}
	}
}

// TestProxyPeer 检查拉流连接的两端地址和重连编号，保证替换连接不会改写已返回的来源快照。
func TestProxyPeer(t *testing.T) {
	r := NewRegistry(Config{})
	p := &Publisher{stream: &Stream{reg: r}}
	p.SetPullPeer(rtmp.Peer{Local: textAddr("127.0.0.1:1234")})
	if p.stream.Sock() != nil {
		t.Fatal("连接地址不完整时不应返回来源")
	}
	peer := rtmp.Peer{Local: textAddr("127.0.0.1:1234"), Remote: textAddr("10.0.0.1:1935")}
	p.SetPullPeer(peer)
	first := p.stream.Sock()
	peer.Local = textAddr("127.0.0.1:5678")
	p.SetPullPeer(peer)
	second := p.stream.Sock()
	if first == nil || second == nil || first.LocalPort != 1234 || second.LocalPort != 5678 ||
		second.PeerPort != 1935 || second.PeerIP != "10.0.0.1" || second.LocalIP != "127.0.0.1" ||
		first.Identifier == "" || first.Identifier == second.Identifier {
		t.Fatalf("来源地址或编号错误，首次 %+v，重连后 %+v", first, second)
	}
}
