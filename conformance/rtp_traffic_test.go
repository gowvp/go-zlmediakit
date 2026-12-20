package conformance

import (
	"context"
	"encoding/json"
	"net/netip"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/media"
)

// TestRTP_GBTraffic 按点播端的参数查询同一条国标流，先观察无人观看时的计数，再实际解码后复查。
func TestRTP_GBTraffic(t *testing.T) {
	harness.RequireFFmpeg(t)
	target, err := harness.TargetFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if target.External() {
		t.Skip("需要独立的 RTP 监听端口和注册 Hook")
	}
	pkts := gbPSPackets(t)
	for _, network := range []string{"udp", "tcp"} {
		t.Run(network, func(t *testing.T) {
			h := harness.StartHookServer(t)
			srv := harness.StartServer(t, harness.StartOptions{Hook: h, HookNames: []string{"on_stream_changed"}, ExtraOverlays: []harness.ConfigOverlay{
				hlsOverlay("general", "listen_ip", "0.0.0.0"),
				hlsOverlay("protocol", "enable_hls", "0"), hlsOverlay("protocol", "enable_ts", "0"),
				hlsOverlay("protocol", "enable_fmp4", "0"), hlsOverlay("protocol", "enable_hls_fmp4", "0"),
			}})
			r := shellAPI(t, srv, "openRtpServer", "stream_id", gbPlayStream, "port", "0", "tcp_mode", senderFlag(network == "tcp"))
			if r["code"] != float64(0) || r["port"] == nil {
				t.Fatalf("开收流端口失败 %v", r)
			}
			stop := gbPush(t, network, int(r["port"].(float64)), pkts)
			defer stop()
			gbWaitSchemas(t, srv, "rtmp", "rtsp")
			gbRegistration(t, h, network)
			before := gbTraffic(t, srv, network, 0)
			gbDecodeRTSP(t, srv)
			gbTraffic(t, srv, network, before)
			stop()
			shellAPI(t, srv, "closeRtpServer", "stream_id", gbPlayStream)
			gbWaitSchemas(t, srv)
		})
	}
}

// gbDecodeRTSP 在两次计数采样之间解码双轨，确认实际拉流不影响来源。
func gbDecodeRTSP(t *testing.T, srv harness.Server) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), gbPlayWait)
	defer cancel()
	out, err := gbProbe(ctx, "rtsp", gbPlaybackURLs(srv)["rtsp"])
	if err != nil {
		t.Fatal(err)
	}
	gbCheckFrames(t, "rtsp", out)
}

// gbTraffic 只比对计数增长和速率有效性，因时钟和网络调度影响每次采样的包数。
func gbTraffic(t *testing.T, srv harness.Server, network string, before float64) float64 {
	t.Helper()
	deadline := time.After(gbPlayWait)
	for {
		res := shellAPI(t, srv, "getMediaList", "schema", "rtsp", "vhost", media.DefaultVhost, "app", "rtp", "stream", gbPlayStream)
		rows, ok := res["data"].([]any)
		if !ok || len(rows) != 1 || res["code"] != float64(0) {
			t.Fatalf("查询应仅命中一路 %v", res)
		}
		row := rows[0].(map[string]any)
		total, speed := row["totalBytes"].(float64), row["bytesSpeed"].(float64)
		if total > before && speed > 0 {
			if before == 0 && row["readerCount"] != float64(0) {
				t.Fatalf("无人播放时观众数 %v", row["readerCount"])
			}
			gbOrigin(t, row, network)
			t.Logf("RTSP 累计 %.0f 字节，速率 %.0f 字节/秒", total, speed)
			return total
		}
		select {
		case <-deadline:
			t.Fatalf("累计 %.0f → %.0f，速率 %.0f", before, total, speed)
		case <-time.After(rtpPollInterval):
		}
	}
}

// gbRegistration 核对注册时的来源和轨道，避免只修复稍后查询到的字段。
func gbRegistration(t *testing.T, h *harness.HookServer, network string) {
	t.Helper()
	calls, err := h.WaitFor("/index/hook/on_stream_changed", 2, gbPlayWait)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, c := range calls {
		var row map[string]any
		if err := json.Unmarshal(c.Body, &row); err != nil {
			t.Fatal(err)
		}
		schema := row["schema"].(string)
		seen[schema] = true
		t.Logf("%s 首次累计 %v，首轨丢包 %v", schema, row["totalBytes"], row["tracks"].([]any)[0].(map[string]any)["loss"])
		if row["regist"] != true || schema == "rtsp" && row["totalBytes"] == float64(0) {
			t.Errorf("%s 首包登记时累计值 %v，登记 %v", schema, row["totalBytes"], row["regist"])
		}
		gbOrigin(t, row, network)
	}
	if !seen["rtsp"] || !seen["rtmp"] {
		t.Errorf("缺少注册通知 %v", seen)
	}
}

// gbOrigin 检查同一推流的协议来源、IPv4 地址和双轨丢包字段。TCP 的实际本机地址由网络决定。
func gbOrigin(t *testing.T, row map[string]any, network string) {
	t.Helper()
	if row["originType"] != float64(media.OriginRTPPush) || row["originTypeStr"] != "rtp_push" || row["stream"] != gbPlayStream {
		t.Fatalf("错误的推流来源 %v", row)
	}
	sock := row["originSock"].(map[string]any)
	addr, err := netip.ParseAddr(sock["local_ip"].(string))
	if err != nil || !addr.Is4() || addr.IsUnspecified() != (network == "udp") {
		t.Errorf("%s 本地地址 %v", network, sock["local_ip"])
	}
	tracks := row["tracks"].([]any)
	if len(tracks) != 2 {
		t.Fatalf("双轨未就绪 %v", tracks)
	}
	for _, tr := range tracks {
		track := tr.(map[string]any)
		loss, ok := track["loss"].(float64)
		if !ok || loss != 0 && (row["regist"] != true || loss != -1) {
			t.Errorf("%s %s 无丢包，期望 0 或区间无新包时的 -1，得到 %v", row["schema"], track["codec_id_name"], track["loss"])
		}
	}
}
