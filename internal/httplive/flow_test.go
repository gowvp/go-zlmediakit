package httplive

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/httpclient"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

const (
	// liveThreshold 按 1KB 流量阈值构造相差一个字节的三条独立连接。
	liveThreshold = 1024
	// FLV 文件头、两个标签头尾和普通音频标签的单字节负载。
	fixedFLVBytes = 13 + 15 + 15 + 1
	// 首帧带配置标签，需要四字节帧头；第二帧较小，只占两字节帧头。
	fixedWSBytes = 4 + 2
)

// sizedLive 固定配置标签的大小，让一次播放恰好有两个标签，推流端主动结束。
type sizedLive struct {
	*liveStub
	size int
}

// ConfigFrames 补齐到指定字节数，不依赖编码器对样本的压缩率。
func (s *sizedLive) ConfigFrames(send func(*rtmp.Packet)) {
	send(&rtmp.Packet{Type: rtmp.TypeAudio, Payload: make([]byte, s.size)})
}

// liveReporter 通过实际的 HTTP 回调采集数字，能检测阈值单位、重复上报和错误字段。
func liveReporter(t *testing.T, cfg *config.Config) (*hook.Client, <-chan int) {
	t.Helper()
	reports := make(chan int, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var v struct{ TotalBytes int }
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
			t.Error(err)
			return
		}
		reports <- v.TotalBytes
		if _, err := io.WriteString(w, `{"code":0}`); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	opt := map[string]string{"general.flowThreshold": "1", "hook.enable": "1", "hook.retry": "0", "hook.on_flow_report": srv.URL}
	if _, err := cfg.Update(opt, nil, filepath.Join(t.TempDir(), "flow.ini")); err != nil {
		t.Fatal(err)
	}
	return hook.New(cfg, httpclient.New()), reports
}

// exactLiveStream 从实际连接读到 EOF，WS 保留帧头，两种协议都不计 HTTP 响应头。
func exactLiveStream(t *testing.T, ws bool, total int, idle bool) <-chan int {
	t.Helper()
	cfg := config.New()
	hc, reports := liveReporter(t, cfg)
	hs := httpx.New(cfg)
	reg := media.NewRegistry(func() media.RegistryConfig { return media.RegistryConfig{} })
	New(hs, cfg, hc, reg)
	srv := httptest.NewServer(hs)
	t.Cleanup(srv.Close)
	n := total - fixedFLVBytes
	if ws {
		n -= fixedWSBytes
	}
	src := media.NewSource(media.SchemaRTMP, media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: "size"}, false, nil)
	stub := &sizedLive{&liveStub{rg: ring.New[*rtmp.Packet](4, 1, nil)}, n}
	t.Cleanup(stub.rg.Close)
	src.SetAttachment(stub)
	if idle {
		src.SetAttachment(&idleLive{stub})
	}
	if err := reg.Register(src); err != nil {
		t.Fatal(err)
	}
	readLiveBytes(t, srv.URL, ws, total, idle)
	return reports
}

// readLiveBytes 在空闲流拿够目标数据后断开，其余流确认读到自然结束。
func readLiveBytes(t *testing.T, addr string, ws bool, total int, idle bool) {
	t.Helper()
	var body io.Reader
	if ws {
		conn, br, resp := dialLiveWS(t, strings.TrimPrefix(addr, "http://"), "size")
		if resp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatal(resp.Status)
		}
		if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		defer conn.Close() // 尽力清理：主动断开观众连接
		if idle {
			closeIdleWS(t, conn, br, total)
			return
		}
		body = br
	} else {
		resp, err := (&http.Client{Timeout: 2 * time.Second}).Get(addr + "/live/size.live.flv")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close() // 尽力清理：样本读取完成后回收响应体
		body = resp.Body
	}
	if idle {
		body = io.LimitReader(body, int64(total))
	}
	if got, err := io.Copy(io.Discard, body); err != nil || got != int64(total) {
		t.Fatal(got, total, err)
	}
}

// TestLiveFlowThreshold 校验真实 HTTP 和 WS 字节恰好达标时各报一次，少一字节就不能报。
func TestLiveFlowThreshold(t *testing.T) {
	for _, ws := range []bool{false, true} {
		for _, n := range []int{liveThreshold - 1, liveThreshold, liveThreshold + 1} {
			t.Run(fmt.Sprintf("ws=%t/%d", ws, n), func(t *testing.T) {
				reports := exactLiveStream(t, ws, n, false)
				if n >= liveThreshold {
					select {
					case got := <-reports:
						if got != n {
							t.Fatal("上报流量", got, n)
						}
					case <-time.After(time.Second):
						t.Fatal("缺少流量报告")
					}
				}
				select {
				case got := <-reports:
					t.Fatal("额外上报", got)
				case <-time.After(100 * time.Millisecond):
				}
			})
		}
	}
}

// idleLive 保留媒体订阅，模拟推流方只发一帧就暂停，不能依赖下次写失败发现观众已走。
type idleLive struct{ *sizedLive }

// Subscribe 只发一个标签，测试结束时才关闭帧环。
func (s *idleLive) Subscribe() *ring.Subscriber[*rtmp.Packet] {
	sub := s.rg.Subscribe(ring.SubOptions{NoCache: true})
	s.rg.Write(&rtmp.Packet{Type: rtmp.TypeAudio, Payload: []byte{0xaf}}, true)
	return sub
}

// TestLiveFlowIdle 在没有新帧可发时断开客户端，也应结束统计。
func TestLiveFlowIdle(t *testing.T) {
	for _, ws := range []bool{false, true} {
		t.Run(fmt.Sprint(ws), func(t *testing.T) {
			size := liveThreshold
			if ws {
				size -= 2
			}
			reports := exactLiveStream(t, ws, size, true)
			select {
			case n := <-reports:
				if n != liveThreshold {
					t.Fatal(n)
				}
			case <-time.After(time.Second):
				t.Fatal("观众已断开，仍未上报")
			}
		})
	}
}

// closeIdleWS 等到最后一帧再发送关闭请求，避免先关连接导致服务端尚未推送完整内容。
func closeIdleWS(t *testing.T, conn io.Writer, br io.Reader, total int) {
	t.Helper()
	if got, err := io.CopyN(io.Discard, br, int64(total)); err != nil || got != int64(total) {
		t.Fatal(got, total, err)
	}
	// 客户端发带掩码的空 CLOSE，服务器应答的两字节也计入发送量。
	if _, err := conn.Write([]byte{0x88, 0x80, 0, 0, 0, 0}); err != nil {
		t.Fatal(err)
	}
	var reply [2]byte
	if _, err := io.ReadFull(br, reply[:]); err != nil || reply != [2]byte{0x88, 0} {
		t.Fatal(reply, err)
	}
}
