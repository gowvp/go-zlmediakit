package webapi

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtpserver/rtptest"
)

// rtpOpen 开一个 127.0.0.1 上的收流端口并返回端口号。
func rtpOpen(t *testing.T, e *testEnv, stream string, extra string) int {
	t.Helper()
	m := e.apiJSON(t, "/index/api/openRtpServer?port=0&stream_id="+url.QueryEscape(stream)+"&local_ip=127.0.0.1"+extra)
	if m["code"] != float64(0) || m["port"] == nil {
		t.Fatalf("openRtpServer 失败：%v", m)
	}
	return int(m["port"].(float64))
}

// TestRtpRequiredParams 九个接口缺必填参数时回 -300 和参数列表原文（连接和改 SSRC 的参数更多）。
func TestRtpRequiredParams(t *testing.T) {
	e := startAPI(t, "", nil)
	cases := map[string]struct {
		text   string
		params map[string]string
	}{
		"getRtpInfo":             {`"stream_id"`, map[string]string{"stream_id": "a"}},
		"closeRtpServer":         {`"stream_id"`, map[string]string{"stream_id": "a"}},
		"pauseRtpCheck":          {`"stream_id"`, map[string]string{"stream_id": "a"}},
		"resumeRtpCheck":         {`"stream_id"`, map[string]string{"stream_id": "a"}},
		"openRtpServer":          {`"port", "stream_id"`, map[string]string{"port": "0", "stream_id": "a"}},
		"openRtpServerMultiplex": {`"port", "stream_id"`, map[string]string{"port": "0", "stream_id": "a"}},
		"connectRtpServer":       {`"stream_id", "dst_url", "dst_port"`, map[string]string{"stream_id": "a", "dst_url": "127.0.0.1", "dst_port": "1"}},
		"updateRtpServerSSRC":    {`"stream_id", "ssrc"`, map[string]string{"stream_id": "a", "ssrc": "1"}},
	}
	for api, c := range cases {
		for missing := range c.params {
			q := "?"
			for k, v := range c.params {
				if k != missing {
					q += k + "=" + v + "&"
				}
			}
			m := e.apiJSON(t, "/index/api/"+api+q)
			if m["code"] != float64(-300) || m["msg"] != "Required parameter missed: "+c.text {
				t.Errorf("%s 缺 %s：%v", api, missing, m)
			}
		}
	}
}

// TestRtpSecret 九个接口都要校验 secret：缺失或错误回 -100。
func TestRtpSecret(t *testing.T) {
	e := startAPI(t, "", nil)
	for _, api := range []string{"getRtpInfo", "openRtpServer", "openRtpServerMultiplex", "connectRtpServer", "closeRtpServer", "updateRtpServerSSRC", "listRtpServer", "pauseRtpCheck", "resumeRtpCheck"} {
		for _, q := range []string{"", "&secret=wrong"} {
			_, body := e.do(t, "/index/api/"+api+"?port=0&stream_id=a&dst_url=x&dst_port=1&ssrc=1"+q)
			if want := `"code" : -100`; !strings.Contains(body, want) {
				t.Errorf("%s%s 应是 -100：%s", api, q, body)
			}
		}
	}
}

// eventuallyAPI 轮询条件直到成立或超时。
func eventuallyAPI(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitLimit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("等待超时")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestRtpLifecycle 开、列、改 SSRC、重复开、关、重复关、关后再列的完整流程。
func TestRtpLifecycle(t *testing.T) {
	e := startAPI(t, "", nil)
	if m := e.apiJSON(t, "/index/api/listRtpServer"); m["code"] != float64(0) || m["data"] != nil {
		t.Fatalf("空列表不应有 data：%v", m)
	}
	port := rtpOpen(t, e, "cam1", "&ssrc=5&tcp_mode=1&only_track=2")
	m := e.apiJSON(t, "/index/api/listRtpServer")
	row := m["data"].([]any)[0].(map[string]any)
	if row["stream_id"] != "cam1" || row["port"] != float64(port) || row["ssrc"] != float64(5) || row["tcp_mode"] != float64(1) || row["only_track"] != float64(0) || row["app"] != "rtp" || row["vhost"] != media.DefaultVhost {
		t.Fatalf("列表行不对：%v", row)
	}
	if m := e.apiJSON(t, "/index/api/openRtpServer?port=0&stream_id=cam1"); m["code"] != float64(-300) || m["msg"] != "This stream already exists" {
		t.Fatalf("重复开：%v", m)
	}
	if m := e.apiJSON(t, "/index/api/updateRtpServerSSRC?stream_id=cam1&ssrc=9"); m["code"] != float64(0) {
		t.Fatalf("改 SSRC：%v", m)
	}
	if m := e.apiJSON(t, "/index/api/updateRtpServerSSRC?stream_id=none&ssrc=9"); m["code"] != float64(-500) || m["msg"] != "RtpServer not found by stream_id" {
		t.Fatalf("改不存在的：%v", m)
	}
	for _, hit := range []float64{1, 0} {
		if m := e.apiJSON(t, "/index/api/closeRtpServer?stream_id=cam1"); m["hit"] != hit || m["code"] != float64(0) {
			t.Fatalf("关闭：%v", m)
		}
	}
	if m := e.apiJSON(t, "/index/api/listRtpServer"); m["data"] != nil {
		t.Fatalf("关后应为空：%v", m)
	}
}

// TestRtpLegacyParamsAndSlash 兼容老参数 enable_tcp、only_audio；流 ID 带「/」时列表只显示第一段。
func TestRtpLegacyParamsAndSlash(t *testing.T) {
	e := startAPI(t, "", nil)
	rtpOpen(t, e, "a/b", "&enable_tcp=1&only_audio=1")
	row := e.apiJSON(t, "/index/api/listRtpServer")["data"].([]any)[0].(map[string]any)
	if row["stream_id"] != "a" || row["tcp_mode"] != float64(1) {
		t.Fatalf("老参数或截断不对：%v", row)
	}
}

// TestRtpOpenPortInUse 指定端口被占用时回 -400，文字带原因；多路复用接口默认监听 ::。
func TestRtpOpenPortInUse(t *testing.T) {
	e := startAPI(t, "", nil)
	hold, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close()
	port := hold.LocalAddr().(*net.UDPAddr).Port
	m := e.apiJSON(t, fmt.Sprintf("/index/api/openRtpServer?port=%d&stream_id=busy&local_ip=127.0.0.1", port))
	want := fmt.Sprintf("创建rtp端口 127.0.0.1:%d 失败:address already in use", port)
	if m["code"] != float64(-400) || m["msg"] != want {
		t.Fatalf("端口占用：%v", m)
	}
	mp := e.apiJSON(t, "/index/api/openRtpServerMultiplex?port=0&stream_id=mux")
	if mp["code"] != float64(0) || mp["port"] == nil {
		t.Fatalf("多路复用：%v", mp)
	}
}

// rtpPush 往收流端口推一小段 PS 封装的 RTP 视频流。
func rtpPush(t *testing.T, port int) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "media", "h264_320x240_15.h264"))
	if err != nil {
		t.Fatal(err)
	}
	pkts, err := rtptest.PSRTP(rtptest.H264AccessUnits(data)[:10], rtptest.Options{SSRC: 3, FPS: 15})
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("udp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close() //nolint:errcheck // 尽力清理：测试结束
	for _, p := range pkts {
		if _, err := c.Write(p); err != nil {
			t.Fatal(err)
		}
	}
}

// TestRtpInfoPauseResume 没有流时 getRtpInfo 是 exist=false，暂停和恢复回 -500 且没有 msg；有流后返回推流端信息并可暂停恢复。
func TestRtpInfoPauseResume(t *testing.T) {
	e := startAPI(t, "", nil)
	if m := e.apiJSON(t, "/index/api/getRtpInfo?stream_id=cam"); m["exist"] != false || m["code"] != float64(0) {
		t.Fatalf("没有流：%v", m)
	}
	for _, api := range []string{"pauseRtpCheck", "resumeRtpCheck"} {
		m := e.apiJSON(t, "/index/api/"+api+"?stream_id=cam")
		if _, has := m["msg"]; m["code"] != float64(-500) || has {
			t.Fatalf("%s 找不到：%v", api, m)
		}
	}
	port := rtpOpen(t, e, "cam", "")
	rtpPush(t, port)
	var info map[string]any
	eventuallyAPI(t, func() bool {
		info = e.apiJSON(t, "/index/api/getRtpInfo?stream_id=cam")
		return info["exist"] == true
	})
	if info["peer_ip"] != "127.0.0.1" || info["local_port"] != float64(port) || info["identifier"] != "cam" {
		t.Fatalf("推流端信息：%v", info)
	}
	for _, api := range []string{"pauseRtpCheck?pause_seconds=5&", "resumeRtpCheck?"} {
		if m := e.apiJSON(t, "/index/api/"+api+"stream_id=cam"); m["code"] != float64(0) {
			t.Fatalf("%s：%v", api, m)
		}
	}
}

// TestRtpConnect 连接接口：不是主动模式时回 code -1 和文字，HTTP 仍是 200。
func TestRtpConnect(t *testing.T) {
	e := startAPI(t, "", nil)
	rtpOpen(t, e, "cam", "")
	m := e.apiJSON(t, "/index/api/connectRtpServer?stream_id=cam&dst_url=127.0.0.1&dst_port=1")
	if m["code"] != float64(-1) || m["msg"] != "仅支持tcp主动模式" {
		t.Fatalf("非主动模式：%v", m)
	}
	m = e.apiJSON(t, "/index/api/connectRtpServer?stream_id=nope&dst_url=127.0.0.1&dst_port=1")
	if m["code"] != float64(-1) || m["msg"] != "can not find the stream" {
		t.Fatalf("找不到：%v", m)
	}
}
