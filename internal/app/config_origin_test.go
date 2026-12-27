package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
	"github.com/gowvp/go-zlmediakit/internal/cluster"
	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/flv"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/proxy"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/rtmpmedia"
)

// configOrigin 从缺流事件接入实际代理和 HTTP 拉流，回传第一次尝试结果，避免只检查转换后的参数。
func configOrigin(t *testing.T, values map[string]string) (*proxy.Manager, <-chan error, string) {
	t.Helper()
	cfg := config.New()
	if _, err := cfg.Update(values, nil, filepath.Join(t.TempDir(), "config.ini")); err != nil {
		t.Fatal(err)
	}
	reg := media.NewRegistry(nil)
	streams := rtmpmedia.NewServiceRegistry(func() rtmpmedia.Config { return rtmpmedia.ConfigFrom(cfg.Snapshot()) }, rtmpmedia.Services{Media: reg})
	manager := newProxies(streams, cfg, nil)
	t.Cleanup(manager.Close)
	first := make(chan error, 1)
	stop := cluster.Bind(reg, cfg, func(opt proxy.Options, force bool) (string, error) {
		key, err := manager.AddStreamProxy(opt, force)
		first <- err
		return key, err
	})
	t.Cleanup(stop)
	info := media.MediaInfo{MediaTuple: media.MediaTuple{Vhost: media.DefaultVhost, App: "live", Stream: "test"}, Schema: media.SchemaRTMP}
	reg.NotFound.Emit(media.NotFoundEvent{Info: info})
	return manager, first, info.ShortURL()
}

// TestConfigOriginTimeout 两个源平分握手期限，服务器不回首包时按真实请求的取消时刻判断是否超时。
func TestConfigOriginTimeout(t *testing.T) {
	elapsed := make(chan time.Duration, 1)
	origin := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		start := time.Now()
		<-r.Context().Done()
		elapsed <- time.Since(start)
	}))
	t.Cleanup(origin.Close)
	endpoint := origin.URL + "/%s/%s.flv"
	mgr, first, key := configOrigin(t, map[string]string{"cluster.origin_url": endpoint + ";" + endpoint, "cluster.timeout_sec": "1"})
	select {
	case err := <-first:
		if err == nil {
			t.Fatal("源站未回复，握手不该成功")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("握手没有按时取消")
	}
	select {
	case d := <-elapsed:
		if _, ok := mgr.GetProxyInfo(key); ok {
			t.Fatal("握手失败后仍有代理残留")
		}
		if d < 300*time.Millisecond || d >= time.Second {
			t.Fatalf("两源应平分一秒，实际等待 %v", d)
		}
	case <-time.After(time.Second):
		t.Fatal("源站未收到取消")
	}
}

// TestConfigOriginRetries 首次完成真实 FLV 登记后断流，后续请求返回 404，检查两个重试上限和退出回收。
// 每组最多收到两个请求，按代理消失事件轮询，不用固定延迟推算请求数。
func TestConfigOriginRetries(t *testing.T) {
	for _, retry := range []int32{0, 1} {
		t.Run(fmt.Sprint(retry), func(t *testing.T) {
			origin, count := retryOrigin(t)
			mgr, first, key := configOrigin(t, map[string]string{"cluster.origin_url": origin.URL + "/%s/%s.flv", "cluster.retry_count": fmt.Sprint(retry), "protocol.enable_audio": "0"})
			select {
			case err := <-first:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("未登记媒体源")
			}
			deadline := time.Now().Add(5 * time.Second)
			for {
				if _, ok := mgr.GetProxyInfo(key); !ok {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("代理未注销")
				}
				<-time.After(20 * time.Millisecond)
			}
			if got := count.Load(); got != 1+retry {
				t.Fatalf("请求 %d 次，应有 %d 次", got, 1+retry)
			}
		})
	}
}

// retryOrigin 首次返回四个视频标签，再次请求一律返回 404，让重试次数可以从实际请求数读出。
func retryOrigin(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var count atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		if count.Add(1) != 1 {
			http.NotFound(out, r)
			return
		}
		if err := flv.WriteFileHeader(out, true, false); err != nil {
			t.Error(err)
			return
		}
		meta := rtmp.NewDataPacket(rtmp.EncodeAMF0("onMetaData", rtmp.Object{"videocodecid": 7.0}))
		if err := flv.WriteTag(out, meta); err != nil {
			t.Error(err)
			return
		}
		for i, b := range [][]byte{w.H264Config(), w.H264Key(), w.H264Inter(), w.H264Inter()} {
			if err := flv.WriteTag(out, rtmp.NewForwardedPacket(w.TypeVideo, b, uint32(i*40))); err != nil {
				t.Error(err)
				return
			}
		}
	}))
	t.Cleanup(origin.Close)
	return origin, &count
}
