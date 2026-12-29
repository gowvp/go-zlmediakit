package conformance

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/tools/mediadiff/probe"
	"github.com/pion/rtcp"
	"github.com/pion/rtp/codecs"
	pion "github.com/pion/webrtc/v4"
)

const (
	// 和 whipPionPackets 的 90 kHz 时间戳一致，每秒 15 帧，每三秒一个 IDR。
	firstGOP = 45
	// 九位黑白条码能标出完整十组，足够覆盖三次接入和末尾持续播放。
	firstFrames = 10 * firstGOP
	// 允许 FFmpeg 与 Chrome 在 YUV 转换时每通道平均相差 8 个灰阶，按块比较防止局部破损被整帧平均。
	firstPixelError = 8
	firstBlock      = 16
)

// firstMovie 用固定样片同时校验解码、首屏与重接。条码嵌入画面，无法仅凭 RTP 时间戳冒充显示。
// 单线程固定编码参数，避免受 CPU 核数影响而使用多切片。按帧检查总成本 O(n)。
func firstMovie(t *testing.T) []probe.Packet {
	t.Helper()
	file := filepath.Join(t.TempDir(), "numbered.ts")
	filters := []string{"drawbox=y=0:w=iw:h=24:color=black:t=fill", "drawbox=x=0:y=220:w=20:h=20:color=red:t=fill", "drawbox=x=300:y=220:w=20:h=20:color=cyan:t=fill"}
	for bit := range 9 {
		filters = append(filters, fmt.Sprintf("drawbox=x=%d:y=0:w=32:h=24:color=white:t=fill:enable='mod(trunc(n/%d),2)'", 16+bit*32, 1<<bit))
	}
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=15",
		"-vf", strings.Join(filters, ","), "-frames:v", strconv.Itoa(firstFrames), "-c:v", "libx264", "-threads", "1",
		"-profile:v", "baseline", "-bf", "0", "-g", strconv.Itoa(firstGOP), "-sc_threshold", "0", "-preset", "ultrafast", file)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("H264 TS sha256=%x", sha256.Sum256(raw))
	m, err := probe.Run(t.Context(), file, probe.Options{ShowData: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Packets) != firstFrames || len(m.Streams) != 1 || m.Streams[0].Codec != "h264" || m.Streams[0].FrameRate != 15 {
		t.Fatal("样片帧数或编码不符", len(m.Packets), m.Streams)
	}
	for i, p := range m.Packets {
		if p.Key != (i%firstGOP == 0) || len(p.Data) == 0 {
			t.Fatal("样片关键帧位置或数据异常", i)
		}
	}
	return m.Packets
}

// firstSource 只用本轮连接的发送时间与发布者收到的 PLI，避免把其他客户端的反馈算进来。
type firstSource struct {
	name     string
	movie    []probe.Packet
	mu       sync.Mutex
	progress chan int
	sent     []int64
	pli      []int64
}

// startFirstSource 复用 WHIP 的分片与实时节奏。即使收到 PLI 也不插入额外 IDR，确保能区分已有缓存与下个关键帧。
func startFirstSource(t *testing.T, s harness.Server, movie []probe.Packet, name string, cold bool) *firstSource {
	t.Helper()
	pc, tracks := whipPionPeer(t, "v")
	whipPionConnect(t, s, name, pc)
	src := &firstSource{name: name, movie: movie, progress: make(chan int, len(movie))}
	src.listen(t, pc)
	pay := new(codecs.H264Payloader)
	stop := whipPionSend(t, "v", tracks, func(n uint32) [][]byte {
		if int(n) >= len(movie) {
			return nil
		}
		src.mu.Lock()
		src.sent = append(src.sent, time.Now().UnixMilli())
		src.mu.Unlock()
		src.progress <- int(n)
		chunks := pay.Payload(whipPionPayloadSize, movie[n].Data)
		// 中途接入上行时只见到参数集与后续 P 帧，首个 IDR 要到下一组才会送达。
		if n == 0 && cold {
			if len(chunks) < 2 || chunks[0][0]&31 != 24 {
				t.Error("样片缺少独立参数集")
				return nil
			}
			return chunks[:1]
		}
		return chunks
	})
	t.Cleanup(stop)
	codecOnline(t, s, name, true)
	return src
}

// listen 关闭推流时先唤醒反馈读取，再等待协程退出，避免干扰下一次连接。
func (src *firstSource) listen(t *testing.T, pc *pion.PeerConnection) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- src.feedback(pc.GetSenders()[0]) }()
	t.Cleanup(func() {
		if err := pc.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; err != nil && !errors.Is(err, io.EOF) && !errClosedPipe(err) {
			t.Error(err)
		}
	})
}

// feedback 读取解密后的发布端反馈，每个 RTCP 包只检查一次，保留 PLI 的真实时点。
func (src *firstSource) feedback(sender *pion.RTPSender) error {
	for {
		packets, _, err := sender.ReadRTCP()
		if err != nil {
			return err
		}
		for _, pkt := range packets {
			if _, ok := pkt.(*rtcp.PictureLossIndication); ok {
				src.mu.Lock()
				src.pli = append(src.pli, time.Now().UnixMilli())
				src.mu.Unlock()
			}
		}
	}
}

// await 等发端实际发到指定帧，避免从启动时间推算进度时混入连接与转码耗时。
func (src *firstSource) await(t *testing.T, frame int) {
	t.Helper()
	timer := time.NewTimer(rtcDeadline)
	defer timer.Stop()
	for {
		select {
		case n := <-src.progress:
			if n == frame {
				return
			}
		case <-timer.C:
			t.Fatal("没有到达源帧", frame)
		}
	}
}

// picture 独立解码条码指向的源画面，整幅比较浏览器实际显示像素，避免残缺、绿屏和时间戳错配。
func (src *firstSource) picture(t *testing.T, b *rtcChrome, id int) {
	t.Helper()
	if id < 0 || id >= len(src.movie) {
		t.Fatal("源帧索引越界", id)
	}
	var data bytes.Buffer
	for _, pkt := range src.movie[id-id%firstGOP : id+1] {
		data.Write(pkt.Data)
	}
	// 颜色转换前按 Chrome 画布的双线性采样还原色度，避免边缘插值差异影响判断。
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-f", "h264", "-i", "pipe:0", "-vf", fmt.Sprintf("select='eq(n,%d)',scale=320:240:flags=bilinear,format=yuv444p", id%firstGOP), "-frames:v", "1", "-pix_fmt", "rgba", "-f", "rawvideo", "pipe:1")
	cmd.Stdin = &data
	want, err := cmd.Output()
	if err != nil {
		t.Fatal("首屏源帧解码失败", err)
	}
	var got []byte
	b.eval(t, "firstPixels()", &got)
	if len(want) != 320*240*4 || len(want) != len(got) {
		t.Fatal("首屏大小不对", len(want), len(got))
	}
	if diff := firstPixelDiff(got, want); diff > firstPixelError {
		t.Fatalf("首屏 #%d 与源画面局部平均相差 %.2f 个灰阶", id, diff)
	}
}

// firstPixelDiff 一次遍历 320×240 的 RGB 数据，统计最差的 16×16 区域，不比较透明通道。
func firstPixelDiff(got, want []byte) float64 {
	var blocks [240 / firstBlock][320 / firstBlock]int
	worst := 0
	for i, v := range got {
		if i%4 == 3 {
			continue
		}
		d := int(v) - int(want[i])
		x, y := i/4%320/firstBlock, i/4/320/firstBlock
		blocks[y][x] += max(d, -d)
		worst = max(worst, blocks[y][x])
	}
	return float64(worst) / (firstBlock * firstBlock * 3)
}
