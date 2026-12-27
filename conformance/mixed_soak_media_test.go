//go:build zlmsoak

package conformance

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/pion/rtp/codecs"
	pion "github.com/pion/webrtc/v4"
)

// mixedCount 分开记录解码后的视频和音频帧，避免有视频而音轨已停。
type mixedCount struct{ Video, Audio int64 }

// advanced 比较同一接收端的两次计数，只有要求的轨道都在推进才算通过。
func (n mixedCount) advanced(old mixedCount, audio bool) bool {
	return n.Video > old.Video && (!audio || n.Audio > old.Audio)
}

// mixedPlayer 持有独立的解码进程和计数器，让任一路停顿都能定位。
type mixedPlayer struct {
	name                     string
	audio                    bool
	videoFrames, audioFrames atomic.Int64
	cancel                   context.CancelFunc
	done                     chan error
}

// frames 只读原子计数器，采样时不用暂停解码。
func (p *mixedPlayer) frames() mixedCount {
	return mixedCount{p.videoFrames.Load(), p.audioFrames.Load()}
}

// read 按行读取 FFmpeg 的 framecrc，每帧 O(1)，只计入分辨率和采样率都已核实的轨道。
func (p *mixedPlayer) read(r io.Reader) error {
	scanner := bufio.NewScanner(r)
	var video, audio bool
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "#dimensions 0:"):
			video = line == "#dimensions 0: 320x240"
		case strings.HasPrefix(line, "#sample_rate 1:"):
			audio = line == "#sample_rate 1: 44100"
		case strings.HasPrefix(line, "0,"):
			if !video {
				return errors.New("解码后视频不是 320x240")
			}
			p.videoFrames.Add(1)
		case strings.HasPrefix(line, "1,"):
			if !audio || !p.audio {
				return errors.New("解码后音频不是预期的 44100 Hz")
			}
			p.audioFrames.Add(1)
		}
	}
	return scanner.Err()
}

// mixedDecode 解码真实视频与音频，通过无缓冲输出及时发现卡流。只给每个解码器一个线程，控制多路并发开销。
func mixedDecode(t *testing.T, name string, stdin io.Reader, input ...string) *mixedPlayer {
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	p := &mixedPlayer{name: name, audio: stdin == nil, cancel: cancel, done: make(chan error, 1)}
	args := append([]string{"-v", "error", "-nostdin", "-threads", "1", "-filter_threads", "1", "-analyzeduration", "1000000"}, input...)
	args = append(args, "-map", "0:v:0")
	if p.audio {
		args = append(args, "-map", "0:a:0")
	}
	args = append(args, "-fps_mode", "passthrough", "-threads", "1", "-flush_packets", "1", "-f", "framecrc", "-")
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	var log bytes.Buffer
	cmd.Stderr = &log
	cmd.Stdin = stdin
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		if err := p.read(out); err != nil {
			cancel()
			p.done <- err
		}
		err := cmd.Wait()
		if ctx.Err() == nil {
			p.done <- fmt.Errorf("%s 提前退出 %v %s", name, err, log.String())
		}
		close(p.done)
	}()
	return p
}

// mixedRTC 每个播放器独立创建 ICE 和 DTLS 会话，把解密后的 RTP 还原给自己的解码器。
func mixedRTC(t *testing.T, srv harness.Server, stream, name string) *mixedPlayer {
	pc, offer := rtcPeer(t, pion.MimeTypeH264, "")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = w.Close() // 尽力清理：中断未完成的收流
		_ = r.Close() // 尽力清理：释放解码器管道
	})
	p := mixedDecode(t, name, r, "-f", "h264", "-i", "pipe:0")
	ctx, stop := context.WithCancel(t.Context())
	t.Cleanup(stop)
	cancel := p.cancel
	p.cancel = func() {
		stop()
		if err := pc.Close(); err != nil {
			t.Error(err)
		}
		cancel()
	}
	pc.OnTrack(func(tr *pion.TrackRemote, _ *pion.RTPReceiver) {
		if err := mixedPump(tr, w); err != nil && ctx.Err() == nil {
			t.Errorf("%s 接收异常 %v", name, err)
		}
		_ = w.Close() // 尽力清理：通知解码器停止
	})
	answer := mixedOffer(t, srv, stream, offer)
	if err := pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	return p
}

// mixedPump 用 Pion 处理 H264 分片，按到包次序写入，空间只保留当前帧。
func mixedPump(tr *pion.TrackRemote, w io.Writer) error {
	var dec codecs.H264Packet
	for {
		pkt, _, err := tr.ReadRTP()
		if err != nil {
			return err
		}
		data, err := dec.Unmarshal(pkt.Payload)
		if err != nil {
			return err
		}
		if _, err = w.Write(data); err != nil {
			return err
		}
	}
}
