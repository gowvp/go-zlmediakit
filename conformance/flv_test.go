package conformance

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/flv"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/wsx"
)

const (
	// flvWait 限制每次采集和本地探测时间，服务异常时不会挂住整组测试。
	flvWait = 10 * time.Second
	// flvVideoFrames 取连续六帧，确保拿到了视频数据和配置。
	flvVideoFrames = 6
	// flvSampleLimit 限制单路样本大小，只有前几个完整标签会进入解码器。
	flvSampleLimit = 4 << 20
)

// TestFLV_live 用同一路 H264+AAC 依次检查四种传输，重连后也应收到能独立解码的片段。
// 加入时刻不同会改变时间戳和音视频交错次序，所以只录文件头和实际媒体轨道。
func TestFLV_live(t *testing.T) {
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "发布 live/flv41 并从四个入口播放"})
	c.Doc("RTMP 推流后的四种 FLV 播放", func(srv harness.Server) (any, error) {
		push, err := harness.PushRTMP(t.Context(), "rtmp://"+harness.ServerAddr(srv, srv.Ports().RTMP)+"/live/flv41", harness.StreamSpec{Video: "h264", Audio: "aac"})
		if err != nil {
			return nil, err
		}
		defer func() {
			if err := push.Stop(); err != nil {
				t.Errorf("结束推流: %v %s", err, push.Logs())
			}
		}()
		out := map[string]any{}
		for _, scheme := range []string{"http", "https", "ws", "wss"} {
			sample, err := liveSample(t.Context(), srv, scheme, "flv", flvClip)
			if err != nil {
				return nil, fmt.Errorf("%s 拉流: %w %s", scheme, err, push.Logs())
			}
			tracks, err := flvProbe(t, sample)
			if err != nil {
				return nil, fmt.Errorf("%s 解码: %w", scheme, err)
			}
			out[scheme] = map[string]any{"header": fmt.Sprintf("%x", sample[:9]), "tracks": tracks}
		}
		return out, srv.Alive()
	})
}

// liveSample 对 TLS 和明文请求使用相同的 HTTP 客户端，升级后只接受 WebSocket 二进制帧。
func liveSample(ctx context.Context, srv harness.Server, scheme, ext string, clip func(io.Reader) ([]byte, error)) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, flvWait)
	defer cancel()
	base := srv.HTTPBaseURL()
	if scheme == "https" || scheme == "wss" {
		base = "https://" + harness.ServerAddr(srv, srv.Ports().HTTPS)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/live/flv41.live."+ext, nil)
	if err != nil {
		return nil, err
	}
	ws := scheme == "ws" || scheme == "wss"
	if ws {
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Version", "13")
		req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} // 仅连接本地对照台自签名证书
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }() // 尽力清理：主动断开直播连接
	mime := map[string]string{"flv": "video/x-flv", "ts": "video/mp2t", "mp4": "video/mp4"}
	if !ws && resp.StatusCode == http.StatusOK && resp.Header.Get("Content-Type") == mime[ext]+"; charset=utf-8" {
		return clip(resp.Body)
	}
	if !ws || resp.StatusCode != http.StatusSwitchingProtocols {
		return nil, fmt.Errorf("响应 %s %v", resp.Status, resp.Header)
	}
	stop := context.AfterFunc(ctx, func() { _ = resp.Body.Close() }) // 尽力清理：升级后读超时也要关连接
	defer stop()
	return clip(&flvWSReader{src: resp.Body})
}

// flvWSReader 去掉帧头，让播放器能连续读取被分到多帧的单个标签。
type flvWSReader struct {
	src  io.Reader
	left uint64
}

// Read 限制每次读取不越过当前帧，服务器发来的帧不能带掩码。
func (r *flvWSReader) Read(b []byte) (int, error) {
	if r.left == 0 {
		h, err := wsx.ReadHeader(r.src)
		if err != nil {
			return 0, err
		}
		if h.Masked || h.Opcode != wsx.OpBinary || h.Len == 0 || h.Len > flvSampleLimit {
			return 0, fmt.Errorf("异常直播帧 %+v", h)
		}
		r.left = h.Len
	}
	n, err := r.src.Read(b[:min(uint64(len(b)), r.left)])
	r.left -= uint64(n)
	return n, err
}

// flvClip 使用播放器读到完整音视频标签后再截断，避免解码器把末尾残包当成服务端错误。
func flvClip(r io.Reader) ([]byte, error) {
	var buf bytes.Buffer
	done := errors.New("采样完成")
	video, audio := 0, 0
	err := flv.ParseStream(io.TeeReader(io.LimitReader(r, flvSampleLimit), &buf), func(p *rtmp.Packet) error {
		if p.IsConfigFrame() {
			return nil
		}
		switch p.Type {
		case rtmp.TypeVideo:
			video++
		case rtmp.TypeAudio:
			audio++
		}
		if video >= flvVideoFrames && audio > 0 {
			return done
		}
		return nil
	})
	if !errors.Is(err, done) {
		return nil, fmt.Errorf("样本不足，视频 %d 音频 %d: %v", video, audio, err)
	}
	return buf.Bytes(), nil
}

// flvProbe 对原始标签做轨道探测并强制解码两路，避免只检查流头就通过。
func flvProbe(t *testing.T, b []byte) ([]harness.ProbeStream, error) {
	path := filepath.Join(t.TempDir(), "sample.flv")
	if err := os.WriteFile(path, b, 0600); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(t.Context(), flvWait)
	defer cancel()
	tracks, err := harness.Probe(ctx, path, flvWait)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-xerror", "-i", path, "-map", "0:v:0", "-map", "0:a:0", "-f", "null", "-")
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("%w %s", err, out)
	}
	return tracks, nil
}
