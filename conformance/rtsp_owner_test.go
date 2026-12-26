package conformance

import (
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

// ownerServer 关闭原包直通、静音和续推，保证只观察本轮真正到达的媒体。
func ownerServer(t *testing.T) harness.Server {
	return harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("rtsp", "directProxy", "0"), hlsOverlay("protocol", "add_mute_audio", "0"), hlsOverlay("protocol", "continue_push_ms", "0"),
	}})
}

// ownerSample 使用同一份 RTP 输入，只改变参数是否已在 SDP 中提供。
func ownerSample(t *testing.T, name string) (string, int, []rtpDepInput) {
	if name == "mp2" {
		sample := mpaSample(t)
		return sample.sdp(), extPT, sample.warmup(sample.payload(t))
	}
	hevc := strings.HasPrefix(name, "h265")
	sdp, input := inbandVideo(t, hevc)
	if strings.HasSuffix(name, "full") {
		if hevc {
			sdp = rtpDepH265Scenarios()[0].pushSDP()
		} else {
			sdp = rtpDepH264Scenarios()[0].pushSDP()
		}
	}
	return sdp, 96, input
}

// ownerArgs 生成同一路流的三个接口共用的身份参数。
func ownerArgs(name string) []string {
	return []string{"schema", "rtsp", "vhost", pusherVhost, "app", "live", "stream", name}
}

// checkEmptyOwner 只握手不推媒体时，不能出现在查询、播放和转推接口里。
func checkEmptyOwner(t *testing.T, s harness.Server, name, raw string) {
	t.Helper()
	args := ownerArgs(name)
	online := shellAPI(t, s, "isMediaOnline", args...)
	info := shellAPI(t, s, "getMediaInfo", args...)
	push := shellAPI(t, s, pusherAdd, append(args, "dst_url", raw+"out", "retry_count", "0", "rtp_type", "0", "timeout_sec", "3")...)
	t.Logf("空发布 online=%v info=%v push=%v", online["online"], info["code"], push["code"])
	if online["online"] != false || info["code"] != float64(-500) || push["code"] != float64(-1) {
		t.Fatal("未送帧的发布者提前可见")
	}
}

// waitingOwner 在另一条连接先发 DESCRIBE，不重连，确保原请求可以跟随后来真正上线的来源。
func waitingOwner(t *testing.T, s harness.Server, raw string) *rtspwire.Client {
	c, err := rtspwire.Dial(harness.ServerAddr(s, s.Ports().RTSP))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Close() // 尽力清理：释放播放会话
	})
	if err := c.Write(rtspwire.Request("DESCRIBE", raw, 1, nil, "")); err != nil {
		t.Fatal(err)
	}
	var timeout net.Error
	if r, err := c.ReadResponse(mpaBeforeFrame); !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("DESCRIBE 提前返回 %v %+v", err, r)
	}
	return c
}

// checkOwnerPlayback 查询注册轨道并重新解码，避免误把被覆盖或停滞的源当成仍在播放。
func checkOwnerPlayback(t *testing.T, s harness.Server, name, raw string) {
	t.Helper()
	info := shellAPI(t, s, "getMediaInfo", ownerArgs(name)...)
	tracks, ok := info["tracks"].([]any)
	if !ok || len(tracks) != 2 {
		t.Fatalf("同名实播者双轨丢失 %v", info)
	}
	probeLive(t, raw, "tcp")
}

// 允许超长：同一流名的发布、先行播放、迟到首帧及两次关流需要在每个独立用例里按顺序进行。
// TestRTSPFirstReady 先握手的发布者迟发数据或关闭时，等待者和已上线的同名双轨源都不应被它抢走。
func TestRTSPFirstReady(t *testing.T) {
	harness.RequireFFmpeg(t)
	s := ownerServer(t)
	for _, name := range []string{"mp2", "h264", "h265", "h264full", "h265full"} {
		t.Run(name, func(t *testing.T) {
			sdp, pt, input := ownerSample(t, name)
			a, raw := inbandPublish(t, s, name, sdp, 1)
			checkEmptyOwner(t, s, name, raw)
			client := waitingOwner(t, s, raw)
			b, err := harness.PushRTSP(t.Context(), raw, harness.StreamSpec{Video: "h264", Audio: "aac", FPS: 25}, "tcp")
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := b.Stop(); err != nil {
					t.Error(err, b.Logs())
				}
			}()
			r, err := client.ReadResponse(3 * time.Second)
			if err != nil || r.Status != 200 || !strings.Contains(r.Body, "H264/90000") || !strings.Contains(strings.ToLower(r.Body), "mpeg4-generic/44100") {
				t.Fatalf("原 DESCRIBE 未等到双轨 %v %+v", err, r)
			}
			checkOwnerPlayback(t, s, name, raw)
			for _, pkt := range input {
				if err := sendDepInput(a, pt, pkt); err != nil {
					t.Logf("后就绪的发布者被断开 %v", err)
					break
				}
			}
			checkOwnerPlayback(t, s, name, raw)
			if err := a.Close(); err != nil {
				t.Fatal(err)
			}
			checkOwnerPlayback(t, s, name, raw)
			if err := b.Stop(); err != nil {
				t.Fatal(err)
			}
			shellWaitFor(t, "实播者关闭后注销", func() bool { return !cameraOnline(t, s, name, "rtsp") })
		})
	}
}

// TestRTSPFullSDPFirstFrame 参数齐全也要等媒体到来；没有竞争者时原会话收到首帧后可以正常上线。
func TestRTSPFullSDPFirstFrame(t *testing.T) {
	s := ownerServer(t)
	for _, name := range []string{"h264full", "h265full"} {
		t.Run(name, func(t *testing.T) {
			sdp, pt, input := ownerSample(t, name)
			p, raw := inbandPublish(t, s, name, sdp, 1)
			checkEmptyOwner(t, s, name, raw)
			c := waitingOwner(t, s, raw)
			for _, pkt := range input {
				if err := sendDepInput(p, pt, pkt); err != nil {
					t.Fatal(err)
				}
			}
			r, err := c.ReadResponse(3 * time.Second)
			if err != nil || r.Status != 200 {
				t.Fatalf("首帧后播放失败 %v %+v", err, r)
			}
			checkInbandSDP(t, r.Body, name == "h265full", false, false)
			if !cameraOnline(t, s, name, "rtsp") {
				t.Fatal("首帧后没有上线")
			}
			if err := p.Close(); err != nil {
				t.Fatal(err)
			}
			shellWaitFor(t, "原发布者关闭后下线", func() bool { return !cameraOnline(t, s, name, "rtsp") })
		})
	}
}

// 允许超长：两路发布的起跑、接收和关闭使用同一组同步信号，完整保留在一个用例里。
// TestRTSPConcurrentReady 两个发布者都完成 RECORD 后一起发帧，用不同编码辨别登记者，并发关闭不能留下同名输出。
func TestRTSPConcurrentReady(t *testing.T) {
	s := ownerServer(t)
	addr := harness.ServerAddr(s, s.Ports().RTSP)
	for i := range 3 {
		name := "both" + strconv.Itoa(i)
		aSDP, aPT, aData := ownerSample(t, "h264full")
		bSDP, bPT, bData := ownerSample(t, "h265full")
		a, raw := inbandPublish(t, s, name, aSDP, 1)
		b, bURL := inbandPublish(t, s, name, bSDP, 1)
		if raw != bURL {
			t.Fatal("发布者没有使用同名流")
		}
		start := make(chan struct{})
		done := make(chan error, 2)
		send := func(pub *rtspwire.Publisher, pt int, data []rtpDepInput) {
			<-start
			for _, pkt := range data {
				if err := sendDepInput(pub, pt, pkt); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}
		go send(a, aPT, aData)
		go send(b, bPT, bData)
		close(start)
		if e1, e2 := <-done, <-done; e1 != nil && e2 != nil {
			t.Fatal(e1, e2)
		}
		first := describeBridge(t, addr, raw)
		if strings.Contains(first, "H264/90000") == strings.Contains(first, "H265/90000") {
			t.Fatal("就绪者不唯一", first)
		}
		go func() { done <- a.Close() }()
		go func() { done <- b.Close() }()
		if err := errors.Join(<-done, <-done); err != nil {
			t.Fatal(err)
		}
		shellWaitFor(t, "并发关闭后下线", func() bool { return !cameraOnline(t, s, name, "rtsp") })
	}
}
