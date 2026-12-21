package conformance

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	pionrtp "github.com/pion/rtp"
	pion "github.com/pion/webrtc/v4"
)

const (
	// bfilterStream 是本组用例推入 live 应用的流名，每个用例独占一台服务，不会重名。
	bfilterStream = "bfilter"
	// bfilterPlay 是 WebRTC 播放入口，推流走 RTSP 后同名 rtsp 流就是播放源。
	bfilterPlay = rtcPath + "type=play&app=live&stream=" + bfilterStream
	// bfilterFrames 是每个观众至少读到的视频帧数（按 RTP 时间戳变化计），25fps 下约 3 秒，覆盖两个 GOP。
	bfilterFrames = 75
	// bfilterDeadline 留出 Docker 转发、DTLS 握手和推流启动的时间。
	bfilterDeadline = 30 * time.Second
	// bfilterViewers 用两个观众证明过滤状态按会话独立。
	bfilterViewers = 2
)

// bfilterDoc 是一个观众收到的 RTP 的摘要。只记录布尔结论，避免把序号、时间戳和包数这类每次都不同的值写进金样。
type bfilterDoc struct {
	// SliceB 表示收到了 slice_type 为 B 的单包、STAP-A 内的 NAL 或 FU-A 起始片。
	SliceB bool `json:"sliceB"`
	// Keyframe 和 ParamSets 证明关键帧与参数集没有被过滤。
	Keyframe  bool `json:"keyframe"`
	ParamSets bool `json:"paramSets"`
	// Fragmented 表示视频里确实出现了 FU-A，用来说明用例覆盖了分片。
	Fragmented bool `json:"fragmented"`
}

// bfilterCaseSpec 描述一组配置与源编码的组合。
type bfilterCaseSpec struct {
	name     string
	bframes  int
	overlays []harness.ConfigOverlay
}

// TestWebRTCBFilter 在同一条含 B 帧的 H.264 流上对照 rtc.bfilter 与 rtsp.directProxy 的组合，
// 通过真实 WHEP 客户端核对收到的帧类型。官方版只在 bfilter=1 且 directProxy=1 时才过滤。
func TestWebRTCBFilter(t *testing.T) {
	harness.RequireFFmpeg(t)
	filter := hlsOverlay("rtc", "bfilter", "1")
	for _, spec := range []bfilterCaseSpec{
		{name: "on", bframes: 2, overlays: []harness.ConfigOverlay{filter}},
		{name: "off", bframes: 2},
		{name: "noB", bframes: 0, overlays: []harness.ConfigOverlay{filter}},
		{name: "directOff", bframes: 2, overlays: []harness.ConfigOverlay{filter, hlsOverlay("rtsp", "directProxy", "0")}},
	} {
		t.Run(spec.name, func(t *testing.T) {
			c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Name: "TestWebRTCBFilter_" + spec.name, Mutates: "推入含 B 帧的 RTSP 流并建立 WebRTC 播放", Start: harness.StartOptions{
				ExtraOverlays: append([]harness.ConfigOverlay{hlsOverlay("rtc", "externIP", "127.0.0.1")}, spec.overlays...),
			}})
			c.Doc("viewers", func(srv harness.Server) (any, error) { return bfilterObserve(t, srv, spec.bframes) })
		})
	}
}

// bfilterObserve 推流后依次建立两个观众，返回各自的摘要；两个观众的结论必须一致。
func bfilterObserve(t *testing.T, srv harness.Server, bframes int) (any, error) {
	t.Helper()
	bfilterPush(t, srv, bframes)
	docs := make([]bfilterDoc, 0, bfilterViewers)
	for range bfilterViewers {
		d, err := bfilterView(t, srv)
		if err != nil {
			return nil, err
		}
		docs = append(docs, d)
	}
	if docs[0] != docs[1] {
		return nil, fmt.Errorf("两个观众的结果不一致 %+v", docs)
	}
	return docs, nil
}

// bfilterPush 用 ffmpeg 经 RTSP 只推入带 B 帧的 H.264 视频。画面叠加噪声并限定码率，使 B 帧超过 MTU 出现 FU-A。
func bfilterPush(t *testing.T, srv harness.Server, bframes int) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	params := fmt.Sprintf("scenecut=0:keyint=25:min-keyint=25:bframes=%d:b-adapt=0:repeat-headers=1", bframes)
	args := []string{
		"-v", "error", "-re", "-f", "lavfi", "-i", "testsrc2=size=640x360:rate=25,noise=alls=40:allf=t",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-preset", "veryfast", "-profile:v", "main", "-bf", fmt.Sprint(bframes), "-g", "25",
		"-x264-params", params, "-b:v", "1500k", "-maxrate", "1500k", "-bufsize", "1500k",
		"-an", "-f", "rtsp", "-rtsp_transport", "tcp",
		"rtsp://" + harness.ServerAddr(srv, srv.Ports().RTSP) + "/live/" + bfilterStream,
	}
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	var logs strings.Builder
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() {
		cancel()
		_ = cmd.Wait() // 尽力清理：测试结束时强制结束推流进程，退出码无意义
	})
	t.Cleanup(stop)
	if ok, tracks := waitMediaInfoTracks(srv, bfilterStream); !ok || !bfilterHasH264(tracks) {
		t.Fatalf("推流视频轨未登记 %v ffmpeg: %s", tracks, logs.String())
	}
}

// bfilterView 建立一个只接收 H.264 的 WebRTC 播放，读够视频帧后返回摘要。
func bfilterView(t *testing.T, srv harness.Server) (bfilterDoc, error) {
	t.Helper()
	pc, offer := rtcPeer(t, pion.MimeTypeH264, "")
	tracks := make(chan *pion.TrackRemote, 1)
	pc.OnTrack(func(tr *pion.TrackRemote, _ *pion.RTPReceiver) { tracks <- tr })
	answer, err := bfilterAnswer(srv, offer)
	if err != nil {
		return bfilterDoc{}, err
	}
	if err = pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: answer}); err != nil {
		return bfilterDoc{}, err
	}
	select {
	case tr := <-tracks:
		video, err := bfilterReadVideo(tr)
		if err != nil {
			return bfilterDoc{}, err
		}
		var doc bfilterDoc
		bfilterScan(video, &doc)
		return doc, nil
	case <-time.After(bfilterDeadline):
		return bfilterDoc{}, fmt.Errorf("未收到视频轨道 %s", pc.ConnectionState())
	}
}

// bfilterAnswer 提交 offer 并取回应答里的 SDP。
func bfilterAnswer(srv harness.Server, offer string) (string, error) {
	resp, err := (&http.Client{Timeout: bfilterDeadline}).Post(srv.HTTPBaseURL()+bfilterPlay, "application/sdp", strings.NewReader(offer))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close() // 尽力清理：释放响应体
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s %s", resp.Status, body)
	}
	var answer struct {
		SDP string `json:"sdp"`
	}
	if err = json.Unmarshal(body, &answer); err != nil || answer.SDP == "" {
		return "", fmt.Errorf("应答缺少 sdp %s", body)
	}
	return answer.SDP, nil
}

// bfilterHasH264 判断登记的轨道里是否有 H.264 视频。官方版会为只有视频的流补静音 AAC，所以不比较轨道总数。
func bfilterHasH264(tracks []map[string]any) bool {
	for _, tr := range tracks {
		if tr["codec_id_name"] == "H264" {
			return true
		}
	}
	return false
}

// bfilterReadVideo 按 RTP 时间戳变化数帧，读够 bfilterFrames 帧后返回全部视频包。
func bfilterReadVideo(tr *pion.TrackRemote) ([]*pionrtp.Packet, error) {
	if err := tr.SetReadDeadline(time.Now().Add(bfilterDeadline)); err != nil {
		return nil, err
	}
	var packets []*pionrtp.Packet
	frames := 0
	var last uint32
	for frames < bfilterFrames {
		p, _, err := tr.ReadRTP()
		if err != nil {
			return nil, err
		}
		if len(packets) == 0 || p.Timestamp != last {
			frames++
		}
		last = p.Timestamp
		packets = append(packets, p)
	}
	return packets, nil
}

// bfilterScan 逐包识别 NAL 类型和 slice_type，不使用被测代码里的解析器，避免实现和断言共用同一处错误。
func bfilterScan(packets []*pionrtp.Packet, doc *bfilterDoc) {
	for _, p := range packets {
		if len(p.Payload) == 0 {
			continue
		}
		switch typ := p.Payload[0] & 31; {
		case typ == 24:
			bfilterScanStapA(p.Payload, doc)
		case typ == 28 && len(p.Payload) >= 2:
			doc.Fragmented = true
			if p.Payload[1]&0x80 != 0 {
				bfilterScanNAL(p.Payload[1]&31, p.Payload[2:], doc)
			}
		case typ < 24:
			bfilterScanNAL(typ, p.Payload[1:], doc)
		}
	}
}

// bfilterScanStapA 遍历聚合包里的每个 NAL。
func bfilterScanStapA(payload []byte, doc *bfilterDoc) {
	for off := 1; off+2 <= len(payload); {
		size := int(payload[off])<<8 | int(payload[off+1])
		off += 2
		if size < 1 || off+size > len(payload) {
			return
		}
		bfilterScanNAL(payload[off]&31, payload[off+1:off+size], doc)
		off += size
	}
}

// bfilterScanNAL 记录参数集、关键帧，并对非 IDR 的 VCL 读出 slice_type 判断 B 帧。
func bfilterScanNAL(typ byte, data []byte, doc *bfilterDoc) {
	switch typ {
	case 5:
		doc.Keyframe = true
	case 7, 8:
		doc.ParamSets = true
	case 1:
		if st := bfilterSliceType(data); st == 1 || st == 6 {
			doc.SliceB = true
		}
	}
}

// bfilterSliceType 读出 slice_header 里第二个 ue(v)，即 slice_type；数据不足返回 -1。
func bfilterSliceType(data []byte) int {
	pos := 0
	read := func() int {
		zeros := 0
		for pos < len(data)*8 && data[pos/8]>>(7-pos%8)&1 == 0 {
			zeros++
			pos++
		}
		pos++
		if zeros > 16 || pos+zeros > len(data)*8 {
			return -1
		}
		v := 1
		for range zeros {
			v = v<<1 | int(data[pos/8]>>(7-pos%8)&1)
			pos++
		}
		return v - 1
	}
	if read() < 0 {
		return -1
	}
	return read()
}
