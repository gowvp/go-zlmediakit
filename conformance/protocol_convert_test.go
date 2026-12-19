package conformance

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/wsclient"
)

// 每个切片都有一个 IDR，给实际播放端留下多个起播点。
const conversionSegments = 24

// conversionOrigin 用独立端口提供同一组 H264/AAC 切片，避免转出测试误读原流。
// 允许超长：同一源站的切片生成、动态索引、监听端口和清理操作集中在本用例内。
func conversionOrigin(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=15", "-f", "lavfi", "-i", "sine=frequency=660:sample_rate=44100", "-t", fmt.Sprint(conversionSegments), "-c:v", "libx264", "-preset", "ultrafast", "-g", "15", "-sc_threshold", "0", "-c:a", "aac", "-f", "hls", "-hls_time", "1", "-hls_list_size", "0", "vod.m3u8")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("制作源流 %v %s", err, out)
	}
	mux := http.NewServeMux()
	mux.Handle("/", http.FileServer(http.Dir(dir)))
	var refresh atomic.Int32
	mux.HandleFunc("/live.m3u8", func(w http.ResponseWriter, r *http.Request) {
		n := int(refresh.Add(1)) - 1
		if n == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		start := min(n, conversionSegments-4)
		var b strings.Builder
		fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXT-X-MEDIA-SEQUENCE:%d\n", start)
		for i := range 4 {
			fmt.Fprintf(&b, "#EXTINF:1,\nvod%d.ts\n", i+start)
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		if _, err := w.Write([]byte(b.String())); err != nil {
			t.Log(err)
		}
	})
	mux.HandleFunc("/input.ts", tsOrigin(dir))
	srv := httptest.NewUnstartedServer(mux)
	if err := srv.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	srv.Listener, err = net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	srv.Start()
	t.Cleanup(srv.Close)
	return "http://" + originHost(t, srv.Listener.Addr().(*net.TCPAddr).Port)
}

// tsOrigin 按切片时长发送持续的 HTTP-TS 流，避免客户端连上前就把整个文件读完。
func tsOrigin(dir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for i := range conversionSegments {
			b, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("vod%d.ts", i)))
			if err != nil {
				http.Error(w, err.Error(), http.StatusNotFound)
				return
			}
			if _, err = w.Write(b); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-ticker.C:
			}
		}
	}
}

// decodeConversion 让两个播放端同时解码，时间戳和接入帧位置由连接时机决定，只比较稳定的图像参数。
func decodeConversion(ctx context.Context, srv harness.Server, name string) error {
	done := make(chan error, 2)
	for scheme, port := range map[string]int{"rtmp": srv.Ports().RTMP, "rtsp": srv.Ports().RTSP} {
		go func() {
			args := []string{"-v", "error", "-analyzeduration", "500000", "-read_intervals", "%+2", "-show_entries", "frame=media_type,pict_type,width,height", "-of", "csv=p=0"}
			if scheme == "rtsp" {
				args = append(args, "-rtsp_transport", "tcp")
			}
			url := scheme + "://" + harness.ServerAddr(srv, port) + "/live/" + name
			out, err := exec.CommandContext(ctx, "ffprobe", append(args, url)...).CombinedOutput()
			if err != nil || !bytes.Contains(out, []byte("audio")) || !bytes.Contains(out, []byte("video,320,240,I")) || !bytes.Contains(out, []byte("320,240,P")) {
				err = fmt.Errorf("%s 解码失败 %v %s", url, err, out)
			}
			done <- err
		}()
	}
	for range 2 {
		if err := <-done; err != nil {
			return err
		}
	}
	return nil
}

// conversionWS 走真实 WS-FLV 握手，检查服务端首个二进制帧包含 FLV 文件头。
func conversionWS(ctx context.Context, srv harness.Server, name string) error {
	addr := "ws://" + harness.ServerAddr(srv, srv.Ports().HTTP) + "/live/" + name + ".live.flv"
	conn, _, err := wsclient.Dial(ctx, addr, wsclient.DialOptions{})
	if err != nil {
		return err
	}
	defer func() {
		_ = conn.Close(websocket.StatusNormalClosure, "") // 尽力清理：代理删除前释放连接
	}()
	typ, b, err := conn.Read(ctx)
	if err != nil || typ != websocket.MessageBinary || !bytes.HasPrefix(b, []byte("FLV")) {
		return fmt.Errorf("WS-FLV %v type=%v bytes=%x", err, typ, b[:min(len(b), 12)])
	}
	return nil
}

// TestProtocolConvert 验证输入源只通过 addStreamProxy 进入服务器，逐一检查实际转出和删除。
func TestProtocolConvert(t *testing.T) {
	harness.RequireFFmpeg(t)
	origin := conversionOrigin(t)
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "添加并删除 HLS 与 HTTP-TS 代理"})
	for _, path := range []string{"live.m3u8", "vod.m3u8", "input.ts"} {
		c.Doc(path, func(srv harness.Server) (any, error) {
			name := "relay" + strings.Split(path, ".")[0]
			add := shellAPI(t, srv, "addStreamProxy", "vhost", "__defaultVhost__", "app", "live", "stream", name, "url", origin+"/"+path+"?test=1", "enable_hls", "0")
			if add["code"] != float64(0) {
				return nil, fmt.Errorf("添加 %s 失败 %v", path, add)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			if err := decodeConversion(ctx, srv, name); err != nil {
				return nil, err
			}
			if err := conversionWS(ctx, srv, name); err != nil {
				return nil, err
			}
			media := shellAPI(t, srv, "getMediaList", "schema", "rtmp", "app", "live", "stream", name)
			rows, ok := media["data"].([]any)
			if !ok || len(rows) != 1 {
				return nil, fmt.Errorf("%s 未登记 %v", path, media)
			}
			tracks, _ := rows[0].(map[string]any)["tracks"].([]any)
			if len(tracks) != 2 {
				return nil, fmt.Errorf("%s 轨道错误 %v", path, tracks)
			}
			codecs := map[string]any{}
			for _, track := range tracks {
				m := track.(map[string]any)
				codecs[fmt.Sprint(m["codec_id_name"])] = m["ready"]
			}
			del := shellAPI(t, srv, "delStreamProxy", "key", "__defaultVhost__/live/"+name)
			return map[string]any{"add": add, "del": del, "codecs": codecs}, nil
		})
	}
}
