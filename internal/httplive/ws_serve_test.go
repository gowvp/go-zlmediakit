package httplive

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/httpx"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/ring"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/wsx"
)

// TestServeWS_flvHead 有流时 WebSocket 升级后先收到以 FLV 开头的二进制帧。
// 允许超长：起假源、建立 WebSocket 升级与解析二进制帧需保持时序连贯
func TestServeWS_flvHead(t *testing.T) {
	cfg := config.New()
	hs := httpx.New(cfg)
	reg := media.NewRegistry(func() media.RegistryConfig {
		return media.RegistryConfig{MaxStreamWait: time.Second}
	})
	New(hs, cfg, nil, reg)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }() // 尽力清理：测试结束关闭监听
	go func() { _ = hs.Serve(ln) }()  // 尽力清理：Serve 只在测试进程内跑
	stub := &liveStub{rg: ring.New[*rtmp.Packet](4, 1, nil)}
	ms := media.NewSource(media.SchemaRTMP, media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: "t"}, false, nil)
	ms.SetAttachment(stub)
	if err := reg.Register(ms); err != nil {
		t.Fatal(err)
	}
	_, br, resp := dialLiveWS(t, ln.Addr().String(), "t")
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status %d", resp.StatusCode)
	}
	hd, err := wsx.ReadHeader(br)
	if err != nil {
		t.Fatal(err)
	}
	if hd.Opcode != wsx.OpBinary || hd.Len < 3 {
		t.Fatalf("首帧 %+v", hd)
	}
	payload := make([]byte, hd.Len)
	if _, err := io.ReadFull(br, payload); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(payload, []byte("FLV")) {
		t.Fatalf("负载头 %q", payload[:3])
	}
}

// TestServeWS_noStream 没有流时先 101，再在连接上发 CLOSE 404。
// 允许超长：验证 101 升级后循环读取协议帧直到收到指定 CLOSE 状态码
func TestServeWS_noStream(t *testing.T) {
	cfg := config.New()
	hs := httpx.New(cfg)
	reg := media.NewRegistry(func() media.RegistryConfig {
		return media.RegistryConfig{MaxStreamWait: 50 * time.Millisecond}
	})
	New(hs, cfg, nil, reg)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }() // 尽力清理：测试结束关闭监听
	go func() { _ = hs.Serve(ln) }()  // 尽力清理：Serve 只在测试进程内跑
	_, br, resp := dialLiveWS(t, ln.Addr().String(), "absent")
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status %d", resp.StatusCode)
	}
	deadline := time.After(2 * time.Second)
	for {
		hd, err := wsx.ReadHeader(br)
		if err != nil {
			t.Fatal(err)
		}
		body := make([]byte, hd.Len)
		if _, err := io.ReadFull(br, body); err != nil {
			t.Fatal(err)
		}
		if hd.Opcode == wsx.OpClose {
			if len(body) < 2 {
				t.Fatal("CLOSE 太短")
			}
			code := binary.BigEndian.Uint16(body[:2])
			if code != 404 {
				t.Fatalf("CLOSE 码 %d", code)
			}
			return
		}
		select {
		case <-deadline:
			t.Fatal("未收到 CLOSE")
		default:
		}
	}
}

// TestServeWS_badAttachment 附件类型不对时 CLOSE 500。
// 允许超长：校验异常附件注入后升级连接回送的 500 协议关闭帧
func TestServeWS_badAttachment(t *testing.T) {
	cfg := config.New()
	hs := httpx.New(cfg)
	reg := media.NewRegistry(func() media.RegistryConfig {
		return media.RegistryConfig{MaxStreamWait: time.Millisecond}
	})
	New(hs, cfg, nil, reg)
	ms := media.NewSource(media.SchemaRTMP, media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: "x"}, false, nil)
	ms.SetAttachment(42)
	if err := reg.Register(ms); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }() // 尽力清理：测试结束关闭监听
	go func() { _ = hs.Serve(ln) }()  // 尽力清理：Serve 只在测试进程内跑
	_, br, resp := dialLiveWS(t, ln.Addr().String(), "x")
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status %d", resp.StatusCode)
	}
	deadline := time.After(2 * time.Second)
	for {
		hd, err := wsx.ReadHeader(br)
		if err != nil {
			t.Fatal(err)
		}
		body := make([]byte, hd.Len)
		if _, err := io.ReadFull(br, body); err != nil {
			t.Fatal(err)
		}
		if hd.Opcode == wsx.OpClose {
			if len(body) < 2 {
				t.Fatal("CLOSE 太短")
			}
			code := binary.BigEndian.Uint16(body[:2])
			if code != 500 {
				t.Fatalf("CLOSE %d", code)
			}
			return
		}
		select {
		case <-deadline:
			t.Fatal("未收到 CLOSE")
		default:
		}
	}
}
