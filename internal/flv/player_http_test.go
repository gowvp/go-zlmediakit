package flv

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// TestPlayer_Play_ok 从 HTTP 测试服务拉 FLV 并解析出标签。
func TestPlayer_Play_ok(t *testing.T) {
	var sample bytes.Buffer
	if err := WriteFileHeader(&sample, false, true); err != nil {
		t.Fatal(err)
	}
	if err := WriteTag(&sample, &rtmp.Packet{Type: rtmp.TypeAudio, Timestamp: 0, Payload: []byte{1}}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(sample.Bytes()) // 尽力清理：测试桩固定返回样本 FLV
	}))
	defer srv.Close()
	p := NewPlayer(srv.Client())
	var n int
	if err := p.Play(context.Background(), srv.URL, func(*rtmp.Packet) error { n++; return nil }); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("标签 %d", n)
	}
}
