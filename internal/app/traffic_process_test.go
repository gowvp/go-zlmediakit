package app

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// Exercise a real MediaServer process and actual RTMP push/play and HTTP-FLV traffic.
// The HTTP viewer is opened and closed between API reads; its traffic must survive.
func TestTrafficStatsProcess(t *testing.T) {
	hp, rp := freePort(t), freePort(t)
	conf := rtmpConf(t, hp, rp, 0)
	p := startProc(t, conf, hp, 0)
	p.waitReady()
	if got := p.api("getTrafficStats", ""); got["enabled"] != false || len(got["data"].([]any)) != 0 {
		t.Fatalf("default must disable traffic: %v", got)
	}
	sink := newHookSink(t)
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
	_, after := read(p)
	if after["generation"] != generation || after["inboundBytes"] != inbound {
		t.Fatalf("remux/viewers changed ingress: %v", after)
	}
	pub.Close()
	p.eventually("publisher also retained", func() bool {
		_, x := read(p)
		return x != nil && x["activeSessions"] == float64(0) && x["outboundBytes"] == after["outboundBytes"]
	})
	p.eventually("traffic callback", func() bool { return sink.has("/traffic") })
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
