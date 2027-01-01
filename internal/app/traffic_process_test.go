package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

// TestTrafficStatsProcess 通过真实 MediaServer 进程验证默认关闭、热启、真实 RTMP/HTTP-FLV 会话字节和回调。
// 允许超长：同一推流依次连接播放端、关闭统计并验证重启后的周期。
func TestTrafficStatsProcess(t *testing.T) {
	hp, rp, sp := freePort(t), freePort(t), freePort(t)
	conf := writeConf(t, t.TempDir(), map[string]string{
		"[rtmp]": fmt.Sprintf("port=%d", rp), "[rtsp]": fmt.Sprintf("port=%d", sp),
		"[protocol]": "enable_rtsp=1", "[hook]": "retry=0",
	}, hp, 0)
	p := startProc(t, conf, hp, 0)
	p.waitReady()
	if got := p.api("getTrafficStats", ""); got["enabled"] != false || len(got["data"].([]any)) != 0 {
		t.Fatalf("default must disable traffic: %v", got)
	}
	sink := newTrafficTestSink(t)
	q := "&hook.enable=1&hook.traffic_interval=1&hook.on_traffic_stats=" + url.QueryEscape(sink.srv.URL+"/traffic")
	if got := p.api("setServerConfig", q); got["changed"] != float64(3) {
		t.Fatalf("could not configure traffic hook: %v", got)
	}
	p.eventually("traffic enabled", func() bool { return p.api("getTrafficStats", "")["enabled"] == true })
	addr := net.JoinHostPort("127.0.0.1", fmt.Sprint(rp))
	pub, err := w.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	if !publishTestStream(pub, "traffic") {
		t.Fatal(pub.Err())
	}
	read := func(p *proc) (map[string]any, map[string]any) {
		snap := p.api("getTrafficStats", "")
		if snap["code"] != float64(0) {
			t.Fatalf("traffic read: %v", snap)
		}
		data, _ := snap["data"].([]any)
		for _, x := range data {
			v := x.(map[string]any)
			if v["app"] == "live" && v["stream"] == "traffic" {
				return snap, v
			}
		}
		return snap, nil
	}
	p.eventually("publisher ingress sampled", func() bool { _, v := read(p); return v != nil && v["inboundBytes"].(float64) > 0 })
	before, v := read(p)
	if v["outboundBytes"] != float64(0) {
		t.Fatalf("outbound before viewers: %v", v)
	}
	generation := v["generation"]
	inbound := v["inboundBytes"]
	for range 2 {
		view, e := w.Dial(addr)
		if e != nil {
			t.Fatal(e)
		}
		if !playTestStream(view, "traffic") {
			view.Close()
			t.Fatal(view.Err())
		}
		view.Close()
	}
	p.eventually("short RTMP viewers retained", func() bool {
		_, x := read(p)
		return x != nil && x["activeSessions"] == float64(1) && x["outboundBytes"].(float64) > 0
	})
	_, rtmp := read(p)
	beforeHTTP := rtmp["outboundBytes"].(float64)
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/live/traffic.live.flv", hp))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("HTTP FLV status %d", resp.StatusCode)
	}
	if _, err = io.ReadFull(resp.Body, make([]byte, 20)); err != nil {
		resp.Body.Close()
		t.Fatal(err)
	}
	resp.Body.Close()
	p.eventually("short HTTP viewer retained", func() bool {
		_, x := read(p)
		return x != nil && x["activeSessions"] == float64(1) && x["outboundBytes"].(float64) > beforeHTTP
	})
	_, afterHTTP := read(p)
	// TCP交织方式真实 DESCRIBE/SETUP/PLAY 后追加已知长度的媒体包。
	// 不依赖旧GOP重放；可精确校验 ingress 只增加一次真实网络写入量。
	wire := append(w.Chunks(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Timestamp: 80, Payload: w.H264Key()}, 7, 128),
		w.Chunks(w.Msg{Type: w.TypeVideo, Stream: w.MediaStream, Timestamp: 120, Payload: w.H264Inter()}, 7, 128)...)
	readRTSPTraffic(t, sp, func() { pub.Write(wire) })
	p.eventually("RTSP viewer retained", func() bool {
		_, x := read(p)
		return x != nil && x["activeSessions"] == float64(1) && x["outboundBytes"].(float64) > afterHTTP["outboundBytes"].(float64)
	})
	_, after := read(p)
	if after["generation"] != generation || after["inboundBytes"] != inbound.(float64)+float64(len(wire)) {
		t.Fatalf("remux/viewers changed ingress: %v", after)
	}
	pub.Close()
	p.eventually("publisher also retained", func() bool {
		_, x := read(p)
		return x != nil && x["activeSessions"] == float64(0) && x["outboundBytes"] == after["outboundBytes"]
	})
	p.eventually("real final callback retained on HTTP 503", func() bool {
		row := sink.final(generation)
		return row != nil && row["inboundBytes"] == after["inboundBytes"] && row["outboundBytes"] == after["outboundBytes"]
	})
	first := sink.first()
	if first == nil || first["freshEpoch"] != true {
		t.Fatal("new epoch first callback missing marker", first)
	}
	if encoded, err := json.Marshal(first); err == nil {
		t.Logf("真实回调样本：%s", encoded)
	} else {
		t.Fatal(err)
	}
	// 元数据观察 GET 不确认、不清理；只有真实回调成功才回收。
	if _, row := read(p); row == nil || row["generation"] != generation {
		t.Fatal("failed callback or GET discarded accumulated traffic", row)
	}
	sink.allowFinal.Store(true)
	p.eventually("final callback successfully acknowledged and cleaned", func() bool { _, row := read(p); return row == nil })
	// 同一流名重新连接从新 generation/零累计开始。
	nextPub, err := w.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer nextPub.Close()
	if !publishTestStream(nextPub, "traffic") {
		t.Fatal(nextPub.Err())
	}
	p.eventually("same stream has new generation", func() bool {
		_, row := read(p)
		return row != nil && row["generation"] != generation && row["outboundBytes"] == float64(0) && row["inboundBytes"] == inbound
	})
	nextPub.Close()
	p.eventually("second final generation cleaned", func() bool { _, row := read(p); return row == nil })
	if got := p.api("setServerConfig", "&hook.on_traffic_stats="); got["changed"] != float64(1) {
		t.Fatalf("could not disable: %v", got)
	}
	p.eventually("disabled after reload", func() bool { return p.api("getTrafficStats", "")["enabled"] == false })
	p.api("setServerConfig", q)
	p.eventually("re-enabled", func() bool { return p.api("getTrafficStats", "")["enabled"] == true })
	stopRunningProc(t, p)
	next := startProc(t, conf, hp, 0)
	next.waitReady()
	restarted := next.api("getTrafficStats", "")
	if restarted["epoch"] == before["epoch"] || len(restarted["data"].([]any)) != 0 {
		t.Fatalf("restart did not reset epoch %+v", restarted)
	}
}

// trafficTestSink 真实 HTTP 接收端保留请求并故意拒绝最终回执，供外部接口检查。
type trafficTestSink struct {
	srv        *httptest.Server
	mu         sync.Mutex
	records    []map[string]any
	allowFinal atomic.Bool
}

// newTrafficTestSink 在允许最终确认前返回 503，其他回调正常确认。
func newTrafficTestSink(t *testing.T) *trafficTestSink {
	t.Helper()
	s := &trafficTestSink{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var obj map[string]any
		if err := json.NewDecoder(r.Body).Decode(&obj); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.records = append(s.records, obj)
		s.mu.Unlock()
		for _, item := range obj["data"].([]any) {
			row := item.(map[string]any)
			if row["activeSessions"] == float64(0) && !s.allowFinal.Load() {
				if encoded, err := json.Marshal(obj); err == nil {
					t.Logf("真实最终回调样本：%s", encoded)
				} else {
					t.Error(err)
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		if _, err := io.WriteString(w, `{"code":0}`); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// final 查找指定 generation 的最终累计数据，回调失败也能观察到真实请求。
func (s *trafficTestSink) final(generation any) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, record := range s.records {
		for _, item := range record["data"].([]any) {
			row := item.(map[string]any)
			if row["generation"] == generation && row["activeSessions"] == float64(0) {
				return row
			}
		}
	}
	return nil
}

// readRTSPTraffic 连接真实服务器并读到至少一份 TCP 交织 RTP 负载。
// 允许超长：完整的 DESCRIBE/SETUP/PLAY 和真实包读取需在同一会话中完成。
func readRTSPTraffic(t *testing.T, port int, send func()) {
	t.Helper()
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	p, err := rtspwire.NewPlayer(addr, "rtsp://"+addr+"/live/traffic")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	}()
	sdp, base, err := p.Describe()
	if err != nil {
		t.Fatal(err)
	}
	tracks := rtsp.ParseSDP(sdp).AvailableTracks()
	if len(tracks) == 0 {
		t.Fatal("empty RTSP tracks")
	}
	for i, tr := range tracks {
		control := tr.Control
		if !strings.Contains(control, "://") {
			control = strings.TrimSuffix(base, "/") + "/" + control
		}
		if _, err = p.Setup(control, i*2); err != nil {
			t.Fatal(err)
		}
	}
	if err = p.Play(base); err != nil {
		t.Fatal(err)
	}
	send()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		frame, err := p.ReadFrame(time.Until(deadline))
		if err != nil {
			t.Fatal("RTSP payload missing", err)
		}
		if frame.Channel%2 == 0 && len(frame.Data) >= 12 {
			return
		}
	}
	t.Fatal("RTSP RTP not received")
}

// first 返回首份真实回调，检验新周期身份并留下可复核请求样本。
func (s *trafficTestSink) first() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.records) == 0 {
		return nil
	}
	return s.records[0]
}
