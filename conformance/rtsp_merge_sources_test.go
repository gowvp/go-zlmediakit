package conformance

import (
	"context"
	"encoding/binary"
	"fmt"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

// TestRTSPMergeSources 用相同的大窗口观察转协议与点播的关键帧，另外核对真实代理和组播的播放入口。
func TestRTSPMergeSources(t *testing.T) {
	for _, name := range []string{"bridge", "mute", "video", "vod", "proxy", "multicast"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := mergeSourceOverlay(name)
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "生成独立的媒体源并播放", Start: harness.StartOptions{ExtraOverlays: cfg}})
			c.Doc("播放", func(srv harness.Server) (any, error) {
				switch name {
				case "proxy", "multicast":
					return mergeRelay(t, srv, name)
				case "vod":
					harness.RequireFFmpeg(t)
					installMarker(t, srv)
					packets, err := harness.UDPViewer(t, srv)("/record/control.mp4", 9*time.Second)
					if err != nil {
						return nil, err
					}
					return mergeGOP(t, packets, name)
				default:
					return mergeBridge(t, srv, name)
				}
			})
		})
	}
}

// mergeSourceOverlay 按场景给出配置：转协议与点播用大窗口，无音频场景关闭补静音，点播要有录像目录，组播把 TTL 压到 0。
func mergeSourceOverlay(name string) []harness.ConfigOverlay {
	ms := "400"
	if name == "mute" || name == "video" {
		ms = "0"
	}
	if name == "bridge" || name == "vod" {
		ms = "5000"
	}
	cfg := []harness.ConfigOverlay{hlsOverlay("general", "mergeWriteMS", ms), hlsOverlay("protocol", "continue_push_ms", "0")}
	if name == "video" {
		cfg = append(cfg, hlsOverlay("protocol", "add_mute_audio", "0"))
	}
	if name == "vod" {
		cfg = append(cfg, hlsOverlay("protocol", "mp4_save_path", "./fixture"), hlsOverlay("record", "sampleMS", "40"))
	}
	if name == "multicast" {
		cfg = append(cfg, hlsOverlay("multicast", "udpTTL", "0"))
	}
	return cfg
}

// mergeRelay 复用双轨推流和真实组播控制用例。代理要从新流名解码，删除后还要确认播放器不能再订阅。
func mergeRelay(t *testing.T, srv harness.Server, name string) (any, error) {
	harness.RequireFFmpeg(t)
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	raw, p := proxyCamera(t, srv, "rtsp")
	if name == "multicast" {
		return multicastSetup(t, addr, raw, &[2]int{}), nil
	}
	add := shellAPI(t, srv, "addStreamProxy", "vhost", "__defaultVhost__", "app", "live", "stream", "relay", "url", raw, "enable_hls", "0")
	if add["code"] != float64(0) {
		return nil, fmt.Errorf("代理失败 %v %s", add, p.Logs())
	}
	shellWaitFor(t, "代理上线", func() bool { return streamOnline(srv, "relay") })
	for range 2 {
		probeLive(t, "rtsp://"+addr+"/live/relay", "tcp")
	}
	del := shellAPI(t, srv, "delStreamProxy", "key", "__defaultVhost__/live/relay")
	shellWaitFor(t, "代理注销", func() bool { return !streamOnline(srv, "relay") })
	return []any{add, del}, srv.Alive()
}

// mergeBridge 用定时输入的单轨 H264 区分关键帧分组和每 128ms 一次的补静音触发刷出。
func mergeBridge(t *testing.T, srv harness.Server, name string) (any, error) {
	read := harness.UDPViewer(t, srv)
	pub := rtmpPublisher(t, srv, "merge")
	pub.Send(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Payload: w.H264Config()}, 7)
	ctx, cancel := context.WithTimeout(t.Context(), rtspMergeDeadline)
	done := make(chan error, 1)
	go func() {
		start := time.Now()
		for i := 0; ; i++ {
			select {
			case <-ctx.Done():
				done <- pub.Err()
				return
			case <-time.After(time.Until(start.Add(time.Duration(i) * rtspMergeTick))):
				data := w.H264Inter()
				if i%rtspMergeGOP == 0 {
					data = w.H264Key()
				}
				pub.Send(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Timestamp: uint32(i * 40), Payload: data}, 7)
			}
		}
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	if err := rtspMergeWaitOnline(ctx, srv); err != nil {
		return nil, err
	}
	packets, err := read("/live/merge", 6*time.Second)
	if err != nil {
		return nil, err
	}
	return mergeBridgeResult(t, srv, name, packets)
}

// mergeBridgeResult 核对批首；补静音的两个场景再附上转协议后的轨道列表，两者一起写进金样。
func mergeBridgeResult(t *testing.T, srv harness.Server, name string, packets []rtspwire.UDPSample) (any, error) {
	res, err := mergeGOP(t, packets, name)
	if err != nil || (name != "mute" && name != "video") {
		return res, err
	}
	return map[string]any{"gop": res, "tracks": mergeTrackKinds(t, srv)}, nil
}

// mergeTrackKinds 查询转协议后各协议的轨道，只记编码名、类型和就绪状态的原始顺序；
// 补静音开启时会多出一条静音 AAC，关闭时只剩视频，这是对外可见的查询结果，不能随实现变化。
func mergeTrackKinds(t *testing.T, srv harness.Server) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, schema := range []string{"rtmp", "rtsp"} {
		info := shellAPI(t, srv, "getMediaInfo", "schema", schema, "vhost", "__defaultVhost__", "app", "live", "stream", "merge")
		tracks, _ := info["tracks"].([]any)
		for _, item := range tracks {
			m, _ := item.(map[string]any)
			out[schema] = append(out[schema], fmt.Sprintf("%v/%v/%v/ready=%v", m["codec_id"], m["codec_id_name"], m["codec_type"], m["ready"]))
		}
	}
	return out
}

// mergeCountGroups 统计批首以 SPS/PPS/IDR 开头、两个 P 同批、单个 P 一批的批数。
func mergeCountGroups(groups [][]byte) (sps, pairs, singles int) {
	for _, g := range groups {
		if len(g) >= 3 && g[0] == 7 && g[1] == 8 && g[2] == 5 {
			sps++
		}
		if len(g) == 2 && g[0] == 1 && g[1] == 1 {
			pairs++
		}
		if len(g) == 1 && g[0] == 1 {
			singles++
		}
	}
	return sps, pairs, singles
}

// mergeGOP 按收到的实际 NAL 类型核对每个 GOP 的批首，避免按输入端的关键帧猜测延迟编码的输出。
func mergeGOP(t *testing.T, packets []rtspwire.UDPSample, name string) (any, error) {
	var groups [][]byte
	var seq uint16
	for i, s := range packets {
		n := binary.BigEndian.Uint16(s.Data[2:])
		if i > 0 && n != seq+1 {
			return nil, fmt.Errorf("序号跳变 %d -> %d", seq, n)
		}
		seq = n
		if s.Elapsed < rtspMergeSettle {
			continue
		}
		if len(groups) == 0 || s.Elapsed-packets[i-1].Elapsed > rtspMergeBurstWindow {
			groups = append(groups, nil)
		}
		nal := s.Data[12:]
		if len(nal) > 3 && nal[0]&31 == 24 {
			nal = nal[3:]
		}
		if len(nal) == 0 {
			return nil, fmt.Errorf("空载荷")
		}
		groups[len(groups)-1] = append(groups[len(groups)-1], nal[0]&31)
	}
	sps, pairs, singles := mergeCountGroups(groups)
	t.Logf("%s 共 %d 批，SPS 开头 %d，双 P %d，单 P %d", name, len(groups), sps, pairs, singles)
	if name == "bridge" || name == "vod" {
		if sps < 3 {
			return nil, fmt.Errorf("批首没有连续参数集与 IDR %v", groups)
		}
		return "SPS/PPS/IDR", nil
	}
	if singles < 25 {
		return nil, fmt.Errorf("单帧分组不足 %v", groups)
	}
	return map[string]bool{"连续P帧同批": pairs >= 20}, nil
}
