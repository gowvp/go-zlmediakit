package conformance

import (
	"context"
	"encoding/base64"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

// inbandServer 关闭直通、补静音和断线续推，防止虚构音轨或旧发布影响测量。
func inbandServer(t *testing.T) harness.Server {
	return harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("rtsp", "directProxy", "0"), hlsOverlay("protocol", "add_mute_audio", "0"), hlsOverlay("protocol", "continue_push_ms", "0"),
		hlsOverlay("general", "maxStreamWaitMS", "1000"),
	}})
}

// inbandPublish 核对每一步都能成功，尤其是配置还没到时的 RECORD。
func inbandPublish(t *testing.T, srv harness.Server, name, sdp string, n int) (*rtspwire.Publisher, string) {
	t.Helper()
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	raw := "rtsp://" + addr + "/live/" + name
	pub, err := rtspwire.NewPublisher(addr, raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = pub.Close() // 尽力清理：结束当前推流
	})
	if !pub.Announce(sdp) || pub.SetupAll(sdp) != n || !pub.Record() {
		t.Fatalf("发布失败 %+v", pub.Steps)
	}
	return pub, raw
}

// inbandVideo 仅保留编码声明，把正常的参数集放进第一个 STAP-A 或 AP。
func inbandVideo(t *testing.T, hevc bool) (string, []rtpDepInput) {
	sc := rtpDepH264Scenarios()[0]
	sc.attrs = "a=rtpmap:96 H264/90000\r\na=fmtp:96 packetization-mode=1\r\n"
	if hevc {
		sc = rtpDepH265Scenarios()[0]
		sc.attrs = "a=rtpmap:96 H265/90000\r\n"
	}
	b := rtpDepBuilder{seq: rtpDepSeqBase}
	sc.build(&b)
	if hevc {
		var params [][]byte
		for _, v := range []string{"QAEMAf//AWAAAAMAkAAAAwAAAwA8lZgJ", "QgEBAWAAAAMAkAAAAwAAAwA8oAoIDxZZWaSTK8BaAgAAAwACAAADAB4Q", "RAHBcrRiQA=="} {
			data, err := base64.StdEncoding.DecodeString(v)
			if err != nil {
				t.Fatal(err)
			}
			params = append(params, data)
		}
		b.inputs[0].Payload = hexOf(rtpDepAggregate([]byte{96, 1}, params...))
	}
	return sc.pushSDP(), b.inputs
}

// TestRTSPInband 在没有 SDP 配置的情况下发布，验证单轨和音视频以不同顺序就绪的情况。
func TestRTSPInband(t *testing.T) {
	s := inbandServer(t)
	for _, name := range []string{"h264", "h265", "h264pcma", "h265pcma", "h264Firstpcma", "h265Firstpcma"} {
		t.Run(name, func(t *testing.T) {
			hevc := strings.HasPrefix(name, "h265")
			sdp, packets := inbandVideo(t, hevc)
			n := 1
			if strings.HasSuffix(name, "pcma") {
				sdp += "m=audio 0 RTP/AVP 8\r\na=control:streamid=1\r\n"
				n++
			}
			p, raw := inbandPublish(t, s, name, sdp, n)
			audioFirst := n == 2 && !strings.Contains(name, "First")
			next := 0
			if audioFirst {
				next = 2
				inbandAudio(t, p, 0, next)
			}
			for _, pkt := range packets {
				if err := sendDepInput(p, 96, pkt); err != nil {
					t.Fatal(err)
				}
			}
			if n == 2 {
				inbandAudio(t, p, next, 12)
			}
			got := describeBridge(t, harness.ServerAddr(s, s.Ports().RTSP), raw)
			checkInbandSDP(t, got, hevc, n == 2, audioFirst)
			t.Logf("发布 %v，播放 %s", p.Steps, got)
		})
	}
}

// inbandAudio 用两个连续时间戳使 PCMA 在视频参数之前就能解出一帧。
func inbandAudio(t *testing.T, p *rtspwire.Publisher, from, to int) {
	for i := from; i < to; i++ {
		pkt := rtpDepInput{Seq: uint16(i + 1), TS: uint32(i * 160), Marker: true}
		if err := p.SendInterleaved(2, rtpDepPacket(8, pkt, make([]byte, 160))); err != nil {
			t.Fatal(err)
		}
	}
}

// mpaSample 按编码取立体声音频，避免样本顺序影响测试。
func mpaSample(t *testing.T) extSample {
	samples := extSamples()
	i := slices.IndexFunc(samples, func(s extSample) bool { return s.name == "mp2" })
	if i < 0 {
		t.Fatal("缺少 MP2 样本")
	}
	return samples[i]
}

// 允许超长：同一路发布从等待、断开到同名重推必须串行验证，不能拆到不同会话。
// TestRTSPPendingClose 等待参数时断开推流，旧播放会话应结束，之后可以用相同名字完整重推。
func TestRTSPPendingClose(t *testing.T) {
	s := inbandServer(t)
	addr := harness.ServerAddr(s, s.Ports().RTSP)
	for _, name := range []string{"mp2", "h264", "h265"} {
		t.Run(name, func(t *testing.T) {
			sample := mpaSample(t)
			sdp, packets := inbandVideo(t, name == "h265")
			if len(packets) == 0 {
				t.Fatal("缺少视频配置样本")
			}
			if name == "mp2" {
				sdp = sample.sdp()
			}
			pub, raw := inbandPublish(t, s, name, sdp, 1)
			c, err := rtspwire.Dial(addr)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = c.Close() // 尽力清理：回收控制连接
			}()
			if err := c.Write(rtspwire.Request("DESCRIBE", raw, 1, nil, "")); err != nil {
				t.Fatal(err)
			}
			var timeout net.Error
			if r, err := c.ReadResponse(mpaBeforeFrame); !errors.As(err, &timeout) || !timeout.Timeout() {
				t.Fatalf("提前返回 %v %+v", err, r)
			}
			if err := pub.Close(); err != nil {
				t.Fatal(err)
			}
			if r, err := c.ReadResponse(5 * time.Second); err != nil || r.Status != 404 {
				t.Fatalf("未结束旧播放 %v %+v", err, r)
			}
			retry, next := inbandPublish(t, s, name, sample.sdp(), 1)
			if next != raw {
				t.Fatal("重推地址变化")
			}
			extSend(t, retry, sample.warmup(sample.payload(t)))
			if got := describeBridge(t, addr, raw); !strings.Contains(got, "MPA/90000/2") {
				t.Fatal(got)
			}
		})
	}
}

// TestRTSPMPAState 发布前、首帧后及关闭后，查询、播放和转推必须看到同一状态。
func TestRTSPMPAState(t *testing.T) {
	s := inbandServer(t)
	sample := mpaSample(t)
	p, raw := inbandPublish(t, s, "push", sample.sdp(), 1)
	args := []string{"schema", "rtsp", "vhost", pusherVhost, "app", "live", "stream", "push"}
	before := shellAPI(t, s, "isMediaOnline", args...)
	info := shellAPI(t, s, "getMediaInfo", args...)
	r := shellAPI(t, s, pusherAdd, append(args, "dst_url", raw+"out", "retry_count", "0", "rtp_type", "0", "timeout_sec", "3")...)
	if before["online"] != false || info["code"] != float64(-500) || r["code"] != float64(-1) || r["msg"] != "can not find the source stream" {
		t.Errorf("首帧前 %v 详情 %v 转推 %v", before, info["code"], r)
	}
	extSend(t, p, sample.warmup(sample.payload(t)))
	shellWaitFor(t, "首帧后登记", func() bool { return shellAPI(t, s, "isMediaOnline", args...)["online"] == true })
	info = shellAPI(t, s, "getMediaInfo", args...)
	tracks, ok := info["tracks"].([]any)
	if !ok || len(tracks) != 1 {
		t.Fatal(info)
	}
	tr, ok := tracks[0].(map[string]any)
	if !ok || tr["channels"] != float64(2) || tr["sample_rate"] != float64(48000) || tr["ready"] != true {
		t.Fatal(tr)
	}
	if got := describeBridge(t, harness.ServerAddr(s, s.Ports().RTSP), raw); !strings.Contains(got, "MPA/90000/2") {
		t.Fatal(got)
	}
	mpaPushSDP(t, s)
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	shellWaitFor(t, "关闭后注销", func() bool { return shellAPI(t, s, "isMediaOnline", args...)["online"] == false })
}

// mpaPushSDP 复用测试台的真实客户端触发函数，在 RECORD 应答前取出 ANNOUNCE 原始报文。
func mpaPushSDP(t *testing.T, srv harness.Server) {
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = ln.Close() // 尽力清理：回收临时监听
	}()
	if err := ln.SetDeadline(time.Now().Add(8 * time.Second)); err != nil {
		t.Fatal(err)
	}
	host := strings.Replace(ln.Addr().String(), "0.0.0.0:", "127.0.0.1:", 1)
	if srv.Target() == harness.TargetOracle {
		host = strings.Replace(host, "127.0.0.1:", "host.docker.internal:", 1)
	}
	raw := "rtsp://" + host + "/live/cam"
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	done := make(chan error, 1)
	defer func() { cancel(); <-done }()
	go func() { done <- startOracleClient(ctx, srv, "push", raw) }()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = c.Close() // 尽力清理：收完握手即断开对端
	}()
	if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	wire, err := clientExchange(c, raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("代理握手 %s", wire)
	if !strings.Contains(wire, "ANNOUNCE ") || !strings.Contains(wire, "MPA/90000/2") {
		t.Fatal("代理发布未保持立体声描述")
	}
}

// checkInbandSDP 官方按就绪次序分配编号，但播放描述固定先列视频，再列音频。
func checkInbandSDP(t *testing.T, got string, hevc, mixed, audioFirst bool) {
	t.Helper()
	want := []string{"H264/90000", "sprop-parameter-sets=" + rtpDepH264SPS + "," + rtpDepH264PPS}
	if hevc {
		want = []string{"H265/90000", "sprop-vps=", "sprop-sps=", "sprop-pps="}
	}
	if mixed {
		video, audio, found := strings.Cut(got, "m=audio 0 RTP/AVP 8")
		if !found || !strings.Contains(video, "m=video ") {
			t.Fatalf("应先视频后音频 %s", got)
		}
		v, a, pt := "0", "1", "96"
		if audioFirst {
			v, a, pt = "1", "0", "97"
		}
		if !strings.Contains(video, "m=video 0 RTP/AVP "+pt+"\r\n") || !strings.Contains(video, "a=control:trackID="+v+"\r\n") || !strings.Contains(audio, "a=control:trackID="+a+"\r\n") {
			t.Fatalf("轨道编号与就绪顺序不一致 %s", got)
		}
	}
	for _, part := range want {
		if !strings.Contains(got, part) {
			t.Fatalf("缺少 %s：%s", part, got)
		}
	}
}
