//go:build zlmsoak

package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
)

const (
	// 按业务混压约定，每条代理都消费，每路国标源由两个 WebRTC 客户端播放。
	mixedProxyCount = 20
	mixedCameras    = 5
	mixedPeers      = 10
	// 素材每秒 15 帧，PS 的 RTP 时钟为 90 kHz。
	mixedFPS   = 15
	mixedClock = 90000
	// 采样跨过一轮业务保活，预热另计。
	mixedTick   = 10 * time.Second
	mixedWarmup = time.Minute
)

// mixedSetup 复用同一份 38 键、重启和回读检查，避免压力配置偏离业务启动顺序。
func mixedSetup(t *testing.T, h *harness.HookServer) *harness.Case {
	target, err := harness.TargetFromEnv()
	if err != nil || target.External() || (os.Getenv("ZLM_MIXED") == "race" && target != harness.TargetGo) {
		t.Fatalf("混压只支持隔离实例，竞态要求 Go 服务，当前目标 %v %v", target, err)
	}
	// 官方两架构的构建时间会出现在响应头、404 页面和配置文件，逐字节保留各自的实测结果。
	name := "TestMixedSoak"
	if target == harness.TargetOracle && harness.OraclePlatform() == "linux/arm64" {
		name += "_arm64"
	}
	c := harness.NewCase(t, harness.CaseOptions{Name: name, NeedsLocal: true, Mutates: "独立混压、录像和退出", Start: harness.StartOptions{
		Hook: h, ExtraOverlays: []harness.ConfigOverlay{hlsOverlay("rtc", "port", "0"), hlsOverlay("rtc", "tcpPort", "0")},
	}})
	c.SetVar("rtc.port", "0")
	c.SetVar("rtc.tcpPort", "0")
	owlApplySetup(t, c, true)
	return c
}

// mixedProxyID 录像沿用业务回调用例的名字，其他代理独立命名，检查关闭时使用同一套编号。
func mixedProxyID(i int) string {
	if i == 0 {
		return owlLive
	}
	return fmt.Sprintf("proxy%02d", i)
}

// mixedProxies 让同一台摄像头驱动 20 个独立代理和播放器，避免无人观看触发自动关闭。
func mixedProxies(t *testing.T, c *harness.Case, camera string) []*mixedPlayer {
	camera = strings.Replace(camera, ":"+strconv.Itoa(c.Server().Ports().RTMP)+"/", ":{{rtmp.port}}/", 1)
	var players []*mixedPlayer
	base := "rtmp://" + harness.ServerAddr(c.Server(), c.Server().Ports().RTMP) + "/live/"
	for i := range mixedProxyCount {
		name := mixedProxyID(i)
		args := map[string]any{
			"app": "live", "stream": name, "vhost": "__defaultVhost__", "url": camera, "retry_count": 3, "rtp_type": 0, "timeout_sec": 10,
			"enable_hls_fmp4": true, "enable_audio": true, "enable_rtsp": true, "enable_rtmp": true, "add_mute_audio": true, "auto_close": true,
		}
		owlCheck(t, c, owlPost(t, "addStreamProxy", args))
		players = append(players, mixedDecode(t, name, nil, "-i", base+name))
	}
	return players
}

// mixedGB 给每个接收口独立的 SSRC 和时间线，只有登记成功后才启动播放器。
func mixedGB(t *testing.T, ctx context.Context, c *harness.Case) []*mixedPlayer {
	data, err := os.ReadFile(filepath.Join("..", "testdata", "media", "h264_320x240_15.h264"))
	if err != nil {
		t.Fatal(err)
	}
	units := rtptest.H264AccessUnits(data)
	var players []*mixedPlayer
	for i := range mixedCameras {
		id := fmt.Sprintf("gb%d", i)
		ssrc := uint32(10000 + i)
		port := c.Server().Ports().RTCPortRangeStart + i*2
		c.SetVar(id, strconv.Itoa(port))
		req := owlPost(t, "openRtpServer", map[string]any{"port": "{{" + id + "}}", "stream_id": id, "tcp_mode": 0, "ssrc": ssrc})
		req.Body = bytes.ReplaceAll(req.Body, []byte(`"{{`+id+`}}"`), []byte("{{"+id+"}}"))
		resp := rtpHTTP(c, req, harness.Rule{In: harness.InBody, Path: "port", Equals: "{{" + id + "}}", Reason: "收流口和本轮独立端口块一致"})
		if raw, ok := resp.JSONString("port"); !ok || raw != strconv.Itoa(port) {
			t.Fatalf("开端口 %s %s", id, resp.Body)
		}
		conn := rtpUDPConn(t, port)
		go func() {
			if err := mixedSend(ctx, conn, units, ssrc); err != nil && ctx.Err() == nil {
				t.Errorf("%s 发送失败 %v", id, err)
			}
		}()
	}
	for i := range mixedPeers {
		id := fmt.Sprintf("gb%d", i%mixedCameras)
		hlsWaitOnline(t, c, "rtsp", id, true)
		players = append(players, mixedRTC(t, c.Server(), id, fmt.Sprintf("rtc%02d", i)))
	}
	return players
}

// mixedSend 按 15 fps 持续发 PS，素材循环时继续累加序号和时间戳，内存只保存一个周期。
func mixedSend(ctx context.Context, conn net.Conn, units [][]byte, ssrc uint32) error {
	tick := time.NewTicker(time.Second / mixedFPS)
	defer tick.Stop()
	opt := rtptest.Options{FPS: mixedFPS, SSRC: ssrc}
	for {
		packets, err := rtptest.PSRTP(units, opt)
		if err != nil {
			return err
		}
		for _, packet := range packets {
			if _, err := conn.Write(packet); err != nil {
				return err
			}
			if packet[1]&0x80 == 0 {
				continue
			}
			select {
			case <-ctx.Done():
				return nil
			case <-tick.C:
			}
		}
		opt.StartSeq += uint16(len(packets))
		opt.BaseStamp += uint32(len(units) * mixedClock / mixedFPS)
	}
}

// mixedOffer 保留业务 SDP 入口，每个请求按明确的流名协商，拒绝空回答。
func mixedOffer(t *testing.T, srv harness.Server, stream, offer string) string {
	client := http.Client{Timeout: rtpPollTimeout}
	res, err := client.Post(srv.HTTPBaseURL()+rtcPath+"type=play&app=rtp&stream="+stream, "application/sdp", strings.NewReader(offer))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close() // 尽力清理：释放信令连接
	var answer struct {
		Code int
		SDP  string
		Msg  string
	}
	if err := json.NewDecoder(res.Body).Decode(&answer); err != nil || answer.Code != 0 || answer.SDP == "" {
		t.Fatalf("SDP %s %v %s", stream, err, answer.Msg)
	}
	return answer.SDP
}

// mixedHLS 同时核对 fMP4 初始化段声明和实际解码，避免误读 TS 索引。
func mixedHLS(t *testing.T, srv harness.Server) *mixedPlayer {
	path := srv.HTTPBaseURL() + "/live/" + owlLive + "/hls.fmp4.m3u8"
	client := http.Client{Timeout: rtpPollTimeout}
	resp, err := client.Get(path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() // 尽力清理：释放索引请求
	body, err := io.ReadAll(resp.Body)
	if err != nil || !strings.Contains(string(body), "#EXT-X-MAP:") {
		t.Fatalf("fMP4 索引 %v %s", err, body)
	}
	return mixedDecode(t, "hls", nil, "-i", path)
}

// mixedRecording 检查录像回调、落盘路径、大小和整片解码，再用 ffprobe 核对录像的真实帧数。
func mixedRecording(t *testing.T, srv harness.Server, h *harness.HookServer, duration time.Duration) {
	calls, err := h.WaitFor(owlPrefix+"on_record_mp4", 1, rtpPollTimeout)
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	if err := json.Unmarshal(calls[0].Body, &rec); err != nil {
		t.Fatal(err)
	}
	source, _ := rec["file_path"].(string)
	rel := recordFileRE.FindString(source)
	dir := "/live/" + owlLive + "/"
	if rel == "" || !strings.HasSuffix(source, "/mp4_root"+dir+rel) || rec["stream"] != owlLive {
		t.Fatal("录像串流或路径异常", source)
	}
	path := checkRecordDecode(t, srv, recordRootDir+dir+rel, int64(owlNumber(t, rec, "file_size")))
	cmd := exec.CommandContext(t.Context(), "ffprobe", "-v", "error", "-count_frames", "-select_streams", "v:0", "-show_entries", "stream=nb_read_frames,duration", "-of", "csv=p=0", path)
	out, err := cmd.CombinedOutput()
	var secs float64
	var frames int
	if n, scanErr := fmt.Sscanf(string(out), "%f,%d", &secs, &frames); err != nil || scanErr != nil || n != 2 || secs < duration.Seconds()-1 || frames < int(duration.Seconds()-1)*mixedFPS {
		t.Fatalf("录像不完整 %v %v %s", err, scanErr, out)
	}
	t.Logf("录像 %.3fs 实收 %d 帧", secs, frames)
}

// mixedClose 逐个关闭代理和收流口，查询确认所有业务流都已注销。
func mixedClose(t *testing.T, c *harness.Case, players []*mixedPlayer) {
	for i := range mixedProxyCount {
		owlCheck(t, c, owlPost(t, "close_streams", map[string]any{"schema": "rtsp", "app": "live", "stream": mixedProxyID(i), "force": true}))
	}
	for _, p := range players {
		p.cancel()
	}
	for i := range mixedCameras {
		owlCheck(t, c, owlPost(t, "closeRtpServer", map[string]any{"stream_id": fmt.Sprintf("gb%d", i)}))
	}
	shellWaitFor(t, "全部代理与 GB 流注销", func() bool {
		result := shellAPI(t, c.Server(), "getMediaList", "schema", "rtsp")
		rows, _ := result["data"].([]any)
		for _, row := range rows {
			if row.(map[string]any)["stream"] != "camerartmp" {
				return false
			}
		}
		return result["code"] == float64(0)
	})
}
