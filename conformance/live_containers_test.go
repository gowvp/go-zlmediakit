package conformance

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestHLSFMP4Live 让两种 HLS 和 HTTP-FLV 共用一路真推流，防止新格式覆盖原索引。
// 播放时刻会改变日期、序号与时长，所以金样只取固定索引字段和解码后的轨道。
func TestHLSFMP4Live(t *testing.T) {
	c := containerCase(t)
	c.Doc("同时播放两种 HLS 和 FLV", func(srv harness.Server) (any, error) {
		out := map[string]any{}
		sample, err := liveSample(t.Context(), srv, "http", "flv", flvClip)
		if err != nil {
			return nil, err
		}
		out["flv"], err = flvProbe(t, sample)
		if err != nil {
			return nil, err
		}
		for _, name := range []string{"hls.m3u8", "hls.fmp4.m3u8"} {
			out[name], err = checkHLSContainer(t, srv, name)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
		}
		return out, srv.Alive()
	})
}

// containerCase 把 HLS 写进网站根目录，让同一个 HTTP 客户端能读到初始化段和媒体段。
func containerCase(t *testing.T) *harness.Case {
	t.Helper()
	harness.RequireFFmpeg(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "发布 live/flv41 并检查真实容器", Start: harness.StartOptions{ExtraOverlays: []harness.ConfigOverlay{
		hlsOverlay("protocol", "enable_hls_fmp4", "1"), hlsOverlay("protocol", "hls_save_path", "./www"), hlsOverlay("hls", "segDur", "1"),
	}}})
	srv := c.Server()
	// 测试上下文会在清理前取消。推流先由 Stop 回收，再取消独立上下文。
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	push, err := harness.PushRTMP(ctx, "rtmp://"+harness.ServerAddr(srv, srv.Ports().RTMP)+"/live/flv41", harness.StreamSpec{Video: "h264", Audio: "aac"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := push.Stop(); err != nil {
			t.Errorf("结束推流: %v %s", err, push.Logs())
		}
	})
	return c
}

// checkHLSContainer 检查首片相对路径和 MAP 是否对应，再将实际文件拼接后解码。
// 允许超长：按索引顺序读取版本、初始化段和首片，保留同一个样本和出错位置，方便定位错误引用。
func checkHLSContainer(t *testing.T, srv harness.Server, name string) (any, error) {
	const dir = "/live/flv41/"
	index, err := hlsFetch(srv, dir+name, nil)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(string(index.body)), "\n")
	if index.status != http.StatusOK || len(lines) < 3 {
		return nil, fmt.Errorf("索引不可用 %d %s", index.status, index.body)
	}
	var sample []byte
	var tags []string
	for _, line := range lines {
		if strings.HasPrefix(line, "#EXT-X-VERSION:") {
			tags = append(tags, line)
		}
		if strings.HasPrefix(line, "#EXT-X-MAP:") {
			if line != `#EXT-X-MAP:URI="init.mp4"` {
				return nil, fmt.Errorf("错误 MAP %s", line)
			}
			tags = append(tags, line)
			line = "init.mp4"
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		file, err := hlsFetch(srv, dir+line, nil)
		if err != nil {
			return nil, err
		}
		if file.status != http.StatusOK {
			return nil, fmt.Errorf("%s HTTP %d", line, file.status)
		}
		sample = append(sample, file.body...)
		if line == "init.mp4" {
			continue
		}
		ext := ".ts"
		if name == "hls.fmp4.m3u8" {
			ext = ".mp4"
		}
		if !strings.HasSuffix(line, ext) {
			return nil, fmt.Errorf("切片名错误 %s", line)
		}
		tracks, err := flvProbe(t, sample)
		return map[string]any{"tags": tags, "tracks": tracks}, err
	}
	return nil, fmt.Errorf("没有可解码的切片 %s", index.body)
}

// TestLiveContainers 对各传输都取完整媒体内容，避免假数据仅凭几个起始字节通过。
func TestLiveContainers(t *testing.T) {
	c := containerCase(t)
	c.Doc("TS 和 fMP4 直播", func(srv harness.Server) (any, error) {
		out := map[string]any{}
		for _, ext := range []string{"ts", "mp4"} {
			clip := tsClip
			if ext == "mp4" {
				clip = mp4Clip
			}
			for _, scheme := range []string{"http", "https", "ws", "wss"} {
				key := scheme + "-" + ext
				sample, err := liveSample(t.Context(), srv, scheme, ext, clip)
				if err != nil {
					return nil, fmt.Errorf("%s 取样: %w", key, err)
				}
				out[key], err = flvProbe(t, sample)
				if err != nil {
					return nil, fmt.Errorf("%s 解码: %w", key, err)
				}
			}
		}
		return out, srv.Alive()
	})
}

// tsClip 按 188 字节取整包，积累一段数据后在下一个有效载荷起点截断，避免截断音视频帧。
func tsClip(r io.Reader) ([]byte, error) {
	const size = 188
	const minPackets = 150
	var sample bytes.Buffer
	var pkt [size]byte
	for sample.Len() < flvSampleLimit {
		if _, err := io.ReadFull(r, pkt[:]); err != nil {
			return nil, err
		}
		if pkt[0] != 0x47 {
			return nil, fmt.Errorf("TS 失步 %d", sample.Len())
		}
		if sample.Len() >= minPackets*size && pkt[1]&0x40 != 0 {
			return sample.Bytes(), nil
		}
		sample.Write(pkt[:])
	}
	return nil, fmt.Errorf("TS 样本太长")
}

// mp4Clip 按盒子边界读到足够多的 mdat 结束，以便解码完整的 fMP4 分片。
func mp4Clip(r io.Reader) ([]byte, error) {
	var sample bytes.Buffer
	// 官方版按样本发分片，首个 mdat 可能只有音频，要覆盖整秒音视频。
	const minFragments = 80
	fragments := 0
	var header [8]byte
	for sample.Len() < flvSampleLimit {
		if _, err := io.ReadFull(r, header[:]); err != nil {
			return nil, err
		}
		n := int64(binary.BigEndian.Uint32(header[:]))
		if n < 8 || n > flvSampleLimit {
			return nil, fmt.Errorf("异常盒子长度 %d", n)
		}
		if sample.Len() == 0 && string(header[4:]) != "ftyp" {
			return nil, fmt.Errorf("缺少 ftyp")
		}
		sample.Write(header[:])
		if _, err := io.CopyN(&sample, r, n-8); err != nil {
			return nil, err
		}
		if string(header[4:]) == "mdat" {
			fragments++
		}
		if fragments >= minFragments {
			return sample.Bytes(), nil
		}
	}
	return nil, fmt.Errorf("没有找到 mdat")
}
