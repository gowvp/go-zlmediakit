package conformance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/flv"
	"github.com/gowvp/go-zlmediakit/internal/mpegps"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
)

const (
	// 每包承载 20 毫秒的单声道 G711 音频，采样率为 8000 Hz。
	multiSamples = 160
	multiStep    = 20
	// 预留足够多的样本，播放端拿到完整的 80 个分片后主动停发。
	multiCount = 300
	// 取 40 个连续音频帧，与双音轨 80 个分片的观察时长一致。
	multiClipFrames = 40
	// PS 的三个音频包交替发送，发送速度高于解码速度以缩短用例时长。
	multiInterval = 2 * time.Millisecond
	// 重用流名，检查关闭后再次接入时旧轨道是否被清空。
	multiName = "twoaudio"
)

// TestRTPMultiTrack 在同一条 PS 流中送三路音频，默认容量只允许前两路。
// 第二轮换掉第二路编码和两路样本值，避免把上次连接的缓存当成新帧。
func TestRTPMultiTrack(t *testing.T) {
	harness.RequireFFmpeg(t)
	s := harness.StartServer(t, harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("protocol", "enable_fmp4", "1"), hlsOverlay("protocol", "continue_push_ms", "0"),
	}})
	for i, second := range []int{mpegps.StreamG711A, mpegps.StreamG711U} {
		tracks := []rtptest.Audio{
			{Stream: mpegps.StreamG711A, FrameBytes: multiSamples, IntervalMs: multiStep, Fill: byte(10 + i)},
			{Stream: second, FrameBytes: multiSamples, IntervalMs: multiStep, Fill: byte(60 + i)},
			{Stream: mpegps.StreamG711U, FrameBytes: multiSamples, IntervalMs: multiStep, Fill: 99},
		}
		t.Run(fmt.Sprintf("round%d", i), func(t *testing.T) { checkMultiAudio(t, s, tracks) })
	}
}

// checkMultiAudio 通过 TCP 送入完整 PS 包，排除本机 UDP 丢包对时间线的干扰。
func checkMultiAudio(t *testing.T, s harness.Server, tracks []rtptest.Audio) {
	r := shellAPI(t, s, "openRtpServer", "stream_id", multiName, "port", "0", "tcp_mode", "1")
	port, ok := r["port"].(float64)
	if !ok || port <= 0 {
		t.Fatalf("开启收流失败 %v", r)
	}
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", int(port)), flvWait)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }() // 尽力清理：停止发包后释放测试连接
	if err := conn.SetWriteDeadline(time.Now().Add(flvWait)); err != nil {
		t.Fatal(err)
	}
	packets, err := rtptest.AudioTracks(rtptest.Options{SSRC: 12345, BaseStamp: 90000}, tracks, multiCount)
	if err != nil {
		t.Fatal(err)
	}
	stop := pushMultiAudio(t, conn, packets)
	defer stop()
	args := []string{"schema", "fmp4", "vhost", "__defaultVhost__", "app", "rtp", "stream", multiName}
	var info map[string]any
	shellWaitFor(t, "双音轨注册", func() bool {
		info = shellAPI(t, s, "getMediaInfo", args...)
		return info["code"] == float64(0)
	})
	verifyMultiInfo(t, info, tracks[:2])
	sample := readMultiAudio(t, s, "mp4", mp4Clip)
	single := readMultiAudio(t, s, "flv", multiFLVClip)
	stop()
	if result := shellAPI(t, s, "closeRtpServer", "stream_id", multiName); result["hit"] != float64(1) {
		t.Fatalf("关闭收流失败 %v", result)
	}
	shellWaitFor(t, "多轨流注销", func() bool { return shellAPI(t, s, "isMediaOnline", args...)["online"] == false })
	verifyMultiAudio(t, sample, tracks[:2])
	verifyMultiAudio(t, single, tracks[:1])
}

// pushMultiAudio 按固定节奏发送，读者在轨道注册后仍能拿到连续分片，结束时等发送协程退出。
func pushMultiAudio(t *testing.T, conn net.Conn, packets [][]byte) func() {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		tick := time.NewTicker(multiInterval)
		defer tick.Stop()
		for _, packet := range packets {
			select {
			case <-ctx.Done():
				done <- nil
				return
			case <-tick.C:
			}
			if _, err := conn.Write(rtptest.TCPFrame(packet)); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	return sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("发送 PS 失败 %v", err)
		}
	})
}

// verifyMultiInfo 官方查询时按加入顺序倒序返回两路，帧数取决于查询时机，只核实每路都在走帧。
func verifyMultiInfo(t *testing.T, info map[string]any, inputs []rtptest.Audio) {
	got, ok := info["tracks"].([]any)
	t.Logf("getMediaInfo %v", got)
	if !ok || len(got) != len(inputs) {
		t.Fatalf("应只保留前两条轨道，实际 %v", got)
	}
	for i, raw := range got {
		tr, ok := raw.(map[string]any)
		want := "PCMA"
		if inputs[len(inputs)-1-i].Stream == mpegps.StreamG711U {
			want = "PCMU"
		}
		frames, valid := tr["frames"].(float64)
		if !ok || !valid || frames < 1 || tr["codec_id_name"] != want || tr["sample_rate"] != float64(8000) || tr["ready"] != true {
			t.Fatalf("第 %d 路应为已就绪的 %s，实际 %v", i, want, raw)
		}
	}
}

// readMultiAudio 抓取完整分片，防止在半个样本上结束导致探测结果不稳定。
func readMultiAudio(t *testing.T, s harness.Server, ext string, clip func(io.Reader) ([]byte, error)) []byte {
	client := http.Client{Timeout: flvWait}
	resp, err := client.Get(s.HTTPBaseURL() + "/rtp/" + multiName + ".live." + ext)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }() // 尽力清理：取样完毕即退出播放
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("播放失败 %d", resp.StatusCode)
	}
	sample, err := clip(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return sample
}

// multiFLVClip 截取首条音轨的完整 FLV 标签，检查只支持一条音频的出口没有混入其他帧。
func multiFLVClip(r io.Reader) ([]byte, error) {
	var buf bytes.Buffer
	done := errors.New("音频标签收齐")
	count := 0
	err := flv.ParseStream(io.TeeReader(io.LimitReader(r, flvSampleLimit), &buf), func(p *rtmp.Packet) error {
		if p.Type == rtmp.TypeAudio && !p.IsConfigFrame() {
			count++
		}
		if count == multiClipFrames {
			return done
		}
		return nil
	})
	if !errors.Is(err, done) {
		return nil, fmt.Errorf("只收到 %d 个音频标签，错误 %v", count, err)
	}
	return buf.Bytes(), nil
}

// verifyMultiAudio 对每个实际解码帧核实采样数，同时按压缩包摘要验证轨道身份。
func verifyMultiAudio(t *testing.T, sample []byte, inputs []rtptest.Audio) {
	ctx, cancel := context.WithTimeout(t.Context(), flvWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-show_entries", "packet=stream_index,pts_time,data_hash:frame=stream_index,nb_samples:stream=codec_name,sample_rate", "-show_data_hash", "sha256", "-of", "json", "-i", "pipe:0")
	cmd.Stdin = bytes.NewReader(sample)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe %v %s", err, out)
	}
	var doc multiProbe
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Streams) != len(inputs) {
		t.Fatalf("输出轨道 %v", doc.Streams)
	}
	for i, tr := range doc.Streams {
		codec := "pcm_alaw"
		if inputs[i].Stream == mpegps.StreamG711U {
			codec = "pcm_mulaw"
		}
		if tr.Codec != codec || tr.Rate != "8000" {
			t.Fatalf("第 %d 路应为 %s 8000Hz，实际 %v", i, codec, tr)
		}
		doc.checkFrames(t, i, inputs[i])
	}
}

// checkFrames 对每条轨道分别检查 20 毫秒步长，允许起点随订阅时间变化。
func (doc *multiProbe) checkFrames(t *testing.T, index int, input rtptest.Audio) {
	want := fmt.Sprintf("SHA256:%x", sha256.Sum256(bytes.Repeat([]byte{input.Fill}, multiSamples)))
	frames, packets, last := 0, 0, 0
	for _, item := range doc.Items {
		if item.Index != index {
			continue
		}
		if item.Samples == multiSamples {
			frames++
			continue
		}
		if item.Hash != want {
			t.Fatalf("轨道 %d 串轨 %+v 期望 %s", index, item, want)
		}
		pts := int(item.PTS*1000 + 0.5)
		if packets > 0 && pts-last != multiStep {
			t.Fatalf("轨道 %d 时间戳从 %d 跳到 %d", index, last, pts)
		}
		last = pts
		packets++
	}
	t.Logf("轨道 %d %v 解码 %d 帧，时长 %d ms", index, doc.Streams[index], frames, frames*multiStep)
	if frames != packets || frames != multiClipFrames {
		t.Fatalf("期望每轨 %d 帧，实际有 %d 个包和 %d 帧", multiClipFrames, packets, frames)
	}
}

// multiProbe 同时读取原始压缩包和解码帧，两个证据必须来自同一份截取的分片。
type multiProbe struct {
	Streams []struct {
		Codec string `json:"codec_name"`
		Rate  string `json:"sample_rate"`
	}
	Items []struct {
		Index   int     `json:"stream_index"`
		PTS     float64 `json:"pts_time,string"`
		Hash    string  `json:"data_hash"`
		Samples int     `json:"nb_samples"`
	} `json:"packets_and_frames"`
}
