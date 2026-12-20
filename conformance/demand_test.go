package conformance

import (
	"bytes"
	"context"
	"encoding/hex"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// demandStream 是独立测试进程中的唯一推流，三路必须共享同一个输入。
const demandStream = "demand141"

// TestDemand 用黑色表示无人期间的缓存，白色表示有人后的新画面，直接判断接收端第一帧来自哪里。
func TestDemand(t *testing.T) {
	harness.RequireFFmpeg(t)
	tags := demandTags(t)
	for _, mode := range []string{"default", "enabled", "hook"} {
		t.Run(mode, func(t *testing.T) {
			srv := demandServer(t, mode)
			pub := rtmpPublisher(t, srv, demandStream)
			for round := range 2 {
				start := int64(round * 8000)
				demandSend(t, pub, tags, start, start+2000)
				demandReaders(t, srv, 0)
				clients := demandClients(t, srv)
				demandReaders(t, srv, 1)
				demandSend(t, pub, tags, start+2000, start+7600)
				for schema, p := range clients {
					white := mode == "enabled" || mode == "hook" && schema != "ts"
					p.check(t, schema, white)
				}
				demandSend(t, pub, tags, start+7600, start+8000)
				demandReaders(t, srv, 0)
			}
			rtmpEnd(t, pub)
			shellWaitFor(t, "注销全部输出", func() bool {
				result := shellAPI(t, srv, "getMediaList", "app", "live", "stream", demandStream)
				list, _ := result["data"].([]any)
				return result["code"] == float64(0) && len(list) == 0
			})
		})
	}
}

// demandServer 让 Hook 逐流反转三项配置，检验任一协议的选项不会串到其他输出。
func demandServer(t *testing.T, mode string) harness.Server {
	var opts harness.StartOptions
	if mode != "default" {
		for _, schema := range []string{"rtsp", "ts", "fmp4"} {
			flag := "1"
			if mode == "hook" && schema != "ts" {
				flag = "0"
			}
			opts.ExtraOverlays = append(opts.ExtraOverlays, hlsOverlay("protocol", schema+"_demand", flag))
		}
	}
	if mode == "hook" {
		h := harness.StartHookServer(t)
		h.SetHandler(whipPublish, harness.HookHandler{Body: []byte(`{"code":0,"rtsp_demand":1,"ts_demand":0,"fmp4_demand":1}`)})
		opts.Hook = h
		opts.HookNames = []string{"on_publish"}
	}
	return harness.StartServer(t, opts)
}

// demandTags 生成两轮连续的双轨素材，整秒切换颜色和关键帧，不依赖机器速度推断播放进度。
func demandTags(t *testing.T) []flvTag {
	raw, err := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=black:s=160x120:r=10:d=16,drawbox=color=white:t=fill:enable='gte(mod(t,8),2)'", "-f", "lavfi", "-i", "sine=sample_rate=48000:d=16", "-c:v", "libx264", "-threads", "1", "-profile:v", "baseline", "-g", "10", "-sc_threshold", "0", "-c:a", "aac", "-f", "flv", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	tags, err := parseFLV(raw)
	if err != nil {
		t.Fatal(err)
	}
	return tags
}

// demandSend 按时间范围送出一段真实 RTMP，单轮检查不到一千个标签。
func demandSend(t *testing.T, pub *w.Session, tags []flvTag, start, end int64) {
	for _, tag := range tags {
		if tag.TS < start || tag.TS >= end {
			continue
		}
		data, err := hex.DecodeString(tag.Data)
		if err != nil {
			t.Fatal(err)
		}
		pub.Send(w.Msg{Type: byte(tag.Type), Stream: w.MediaStream, Timestamp: uint32(tag.TS), Payload: data}, uint32(tag.Type))
	}
	pub.Drain("媒体", w.Quiet(rtmpQuiet))
	if pub.Err() != nil || pub.Closed() {
		t.Fatalf("推流中断 %v", pub.Err())
	}
}

// demandReaders 等三路读者都到位后才切换画面，复接前先确认上轮连接均已回收。
func demandReaders(t *testing.T, srv harness.Server, want int) {
	shellWaitFor(t, "三路读者状态", func() bool {
		for _, schema := range []string{"rtsp", "ts", "fmp4"} {
			q := shellAPI(t, srv, "getMediaInfo", "schema", schema, "vhost", "__defaultVhost__", "app", "live", "stream", demandStream)
			if q["readerCount"] != float64(want) {
				return false
			}
		}
		return true
	})
}

type demandClient struct {
	cmd    *exec.Cmd
	log    bytes.Buffer
	frames bytes.Buffer
}

// demandClients 同时启动三个独立解码器，分别验证首帧、帧数和音轨信息。
func demandClients(t *testing.T, srv harness.Server) map[string]*demandClient {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	clients := map[string]*demandClient{}
	for schema, url := range map[string]string{
		"rtsp": "rtsp://" + harness.ServerAddr(srv, srv.Ports().RTSP) + "/live/" + demandStream,
		"ts":   srv.HTTPBaseURL() + "/live/" + demandStream + ".live.ts",
		"fmp4": srv.HTTPBaseURL() + "/live/" + demandStream + ".live.mp4",
	} {
		args := []string{"-hide_banner", "-nostats", "-threads", "1", "-analyzeduration", "500000"}
		if schema == "rtsp" {
			args = append(args, "-rtsp_transport", "tcp")
		}
		// 先记录真实时间戳，再按轨道起点截取。官方复接时部分轨道首帧时间超过两秒。
		args = append(args, "-i", url, "-map", "0:v", "-map", "0:a", "-vf", "showinfo,setpts=PTS-STARTPTS", "-af", "asetpts=PTS-STARTPTS", "-t", "1.3", "-f", "framecrc", "-")
		p := &demandClient{cmd: exec.CommandContext(ctx, "ffmpeg", args...)}
		p.cmd.Stderr = &p.log
		p.cmd.Stdout = &p.frames
		if err := p.cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if p.cmd.ProcessState == nil {
				cancel()
				if err := p.cmd.Wait(); err != nil {
					t.Logf("回收 %s 解码器 %v", schema, err)
				}
			}
		})
		clients[schema] = p
	}
	return clients
}

// check 取解码帧亮度区分黑白，避免把只有初始化数据的连接视为成功。
func (p *demandClient) check(t *testing.T, schema string, white bool) {
	err := p.cmd.Wait()
	log := p.log.String()
	video := regexp.MustCompile(`pts_time:([0-9.]+).*s:160x120 .*mean:\[([0-9]+)`).FindAllStringSubmatch(log, -1)
	// 音频帧从单独的校验流计数，避免两个解码器并发写日志时把音频时间戳读成视频时间戳。
	frames := p.frames.String()
	audio := strings.Count(frames, "\n1,")
	if err != nil || len(video) < 6 || audio < 20 || !strings.Contains(frames, "#sample_rate 1: 48000") {
		t.Errorf("%s 解码失败 %v %s", schema, err, log[max(0, len(log)-1100):])
		return
	}
	t.Logf("%s 视频 %d 帧 %.8s 到 %.8s 秒 亮度 %s 音频 %d 帧", schema, len(video), video[0][1], video[len(video)-1][1], video[0][2], audio)
	prev := -1.0
	for _, frame := range video {
		stamp, parseErr := strconv.ParseFloat(frame[1], 64)
		if parseErr != nil || stamp <= prev {
			t.Fatalf("%s 视频时间戳异常 %v %v", schema, video, parseErr)
		}
		prev = stamp
	}
	if white && video[0][2] != "235" || !white && video[0][2] != "16" {
		t.Errorf("%s 首帧亮度 %s，预期白色=%v", schema, video[0][2], white)
	}
}
