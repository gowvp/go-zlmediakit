package hook

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/traffic"
)

// TestTrafficReporterRetry 累计回调重试不改累计值和采样身份，成功确认后无变化不重复上报。
func TestTrafficReporterRetry(t *testing.T) {
	r := newReceiver(t, textReply(503, "{\"code\":1}"))
	c := New(newConfig(t, map[string]string{"hook.retry": "1", "hook.retry_delay": "0.01"}), nil)
	var gate traffic.Gate
	gate.Enable()
	session := gate.Open(traffic.Key{Vhost: "v", App: "app", Stream: "stream"})
	session.In(12)
	session.Out(30)
	session.Close()
	stop := c.startTrafficReporter(t.Context(), &gate, trafficTarget{r.srv.URL, 30 * time.Millisecond})
	defer stop()
	r.waitN(t, 2)
	a, b := r.at(0).body, r.at(1).body
	for _, key := range []string{"epoch", "sampledAt", "data", "coverage", "freshEpoch"} {
		if !reflect.DeepEqual(a[key], b[key]) {
			t.Fatalf("retry changed %s: %v != %v", key, a[key], b[key])
		}
	}
	row := b["data"].([]any)[0].(map[string]any)
	if row["inboundBytes"] != json.Number("12") || row["outboundBytes"] != json.Number("30") || b["enabled"] != true || b["freshEpoch"] != true {
		t.Fatal(b)
	}
	// 确认最后一次累计后立即清理，跨越多个周期不应多发空报告。
	<-time.After(150 * time.Millisecond)
	if r.count() != 2 || len(gate.Snapshot().Data) != 0 {
		t.Fatal("confirmed idle counters retained or sent again", r.count(), gate.Snapshot())
	}
	previousGeneration := row["generation"]
	session = gate.Open(traffic.Key{Vhost: "v", App: "app", Stream: "stream"})
	session.Out(11)
	session.Close()
	r.waitN(t, 3)
	row = r.at(2).body["data"].([]any)[0].(map[string]any)
	if row["outboundBytes"] != json.Number("11") || row["generation"] == previousGeneration || r.at(2).body["freshEpoch"] != false {
		t.Fatal(row, r.at(2).body)
	}
}

// TestTrafficConfiguration 启用与关闭都从实际 Update 发布配置，已知旧 Hook 总开关保持独立含义。
// 允许超长：同一配置周期顺序验证热启、间隔变更、地址变更和关闭。
func TestTrafficConfiguration(t *testing.T) {
	r := newReceiver(t)
	cfg := newConfig(t, nil)
	c := New(cfg, nil)
	var gate traffic.Gate
	stop := c.StartTraffic(t.Context(), &gate)
	defer stop()
	path := filepath.Join(t.TempDir(), "config.ini")
	update := func(values map[string]string) {
		t.Helper()
		if _, err := cfg.Update(values, nil, path); err != nil {
			t.Fatal(err)
		}
	}
	if gate.Snapshot().Enabled || cfg.Snapshot().Has(config.KeyTrafficHook) {
		t.Fatal("extension changed default config")
	}
	update(map[string]string{config.KeyTrafficHook: r.srv.URL})
	if gate.Snapshot().Enabled {
		t.Fatal("global hook disabled")
	}
	update(map[string]string{"hook.enable": "1"})
	first := gate.Snapshot()
	if !first.Enabled || first.Epoch == "" {
		t.Fatal(first)
	}
	update(map[string]string{config.KeyTrafficInterval: "1"})
	if gate.Snapshot().Epoch != first.Epoch {
		t.Fatal("interval change resets epoch")
	}
	update(map[string]string{config.KeyTrafficHook: ""})
	if gate.Snapshot().Enabled {
		t.Fatal("empty endpoint still collecting")
	}
	update(map[string]string{config.KeyTrafficHook: r.srv.URL})
	second := gate.Snapshot()
	if second.Epoch == first.Epoch {
		t.Fatal("disable/enable reuses epoch")
	}
	update(map[string]string{config.KeyTrafficHook: r.srv.URL + "/next"})
	third := gate.Snapshot()
	if !third.Enabled || third.Epoch == second.Epoch {
		t.Fatal("new callback destination did not reset epoch")
	}
	update(map[string]string{config.KeyTrafficHook: "ftp://example.invalid"})
	if gate.Snapshot().Enabled {
		t.Fatal("unsupported callback URL started collecting")
	}
	update(map[string]string{config.KeyTrafficHook: r.srv.URL})
	update(map[string]string{"hook.enable": "0"})
	if gate.Snapshot().Enabled {
		t.Fatal("global switch still collecting")
	}
}

// TestTrafficFinalFailure 跨多个报告周期失败时保留短连接的完整累计，直到服务端确认成功。
// 允许超长：同一后台报告循环内确认失败、重试、成功回收，保留时序。
func TestTrafficFinalFailure(t *testing.T) {
	release := make(chan struct{})
	arrival := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	reject := textReply(503, `{"code":1}`)
	r := newReceiver(t, reject, reject, func(w http.ResponseWriter) {
		close(arrival)
		select {
		case <-release:
			okReply(w)
		case <-time.After(waitLimit):
			t.Error("test did not release final acknowledgement")
		}
	})
	c := New(newConfig(t, map[string]string{"hook.retry": "0"}), nil)
	var gate traffic.Gate
	gate.Enable()
	session := gate.Open(traffic.Key{Vhost: "v", App: "live", Stream: "test"})
	session.Out(123)
	session.Close()
	stop := c.startTrafficReporter(t.Context(), &gate, trafficTarget{r.srv.URL, 40 * time.Millisecond})
	defer stop()
	select {
	case <-arrival:
	case <-time.After(waitLimit):
		t.Fatal("expected failed callbacks to be retried in next periods")
	}
	snap := gate.Snapshot()
	if len(snap.Data) != 1 || snap.Data[0].OutboundBytes != 123 || !snap.FreshEpoch {
		t.Fatal("lost unconfirmed final data", snap)
	}
	for i := range 3 {
		body := r.at(i).body
		if body["freshEpoch"] != true || !reflect.DeepEqual(body["data"], r.at(0).body["data"]) {
			t.Fatal("pending epoch or cumulative bytes changed", body)
		}
	}
	releaseOnce.Do(func() { close(release) })
	deadline := time.Now().Add(waitLimit)
	for time.Now().Before(deadline) {
		if snap := gate.Snapshot(); len(snap.Data) == 0 && !snap.FreshEpoch {
			return
		}
		<-time.After(5 * time.Millisecond)
	}
	t.Fatal("confirmed cumulative data was not removed", gate.Snapshot())
}
