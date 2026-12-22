package conformance

import (
	"context"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

const (
	// mergeClientsTotal 是推流总时长，足够让中途断开和慢观众都发生在推流期间。
	mergeClientsTotal = 8 * time.Second
	// mergeClientsDropAfter 是中途断开的观众在拉流多久后关闭连接。
	mergeClientsDropAfter = 2 * time.Second
	// mergeClientsHealthy 是正常读数据的观众个数。
	mergeClientsHealthy = 3
)

// mergeClientsReaders 返回 rtsp 流当前的观众数。
func mergeClientsReaders(t *testing.T, srv harness.Server) any {
	t.Helper()
	return shellAPI(t, srv, "getMediaInfo", "schema", "rtsp", "vhost", "__defaultVhost__", "app", "live", "stream", rtspMergeStream)["readerCount"]
}

// mergeStallJoin 让一个观众完成 DESCRIBE、SETUP、PLAY 之后不再读数据，模拟读得很慢的客户端；
// rcvBuf 大于 0 时先把它的内核接收缓冲缩小，堆积会更快顶到服务端。返回关闭它的函数。
func mergeStallJoin(srv harness.Server, rcvBuf int) (func(), error) {
	addr := harness.ServerAddr(srv, srv.Ports().RTSP)
	player, err := rtspwire.NewPlayer(addr, "rtsp://"+addr+"/live/"+rtspMergeStream)
	if err != nil {
		return nil, err
	}
	closeFn := func() { _ = player.Close() } // 尽力清理：关闭慢观众
	if rcvBuf > 0 {
		if err := player.SetReadBuffer(rcvBuf); err != nil {
			closeFn()
			return nil, err
		}
	}
	if err := mergeStallHandshake(player); err != nil {
		closeFn()
		return nil, err
	}
	return closeFn, nil
}

// mergeStallHandshake 对流里已有的每一路媒体都 SETUP（交织通道依次排开），再 PLAY。
func mergeStallHandshake(player *rtspwire.Player) error {
	sdp, base, err := player.Describe()
	if err != nil {
		return err
	}
	vc, ac := rtspMergeControls(sdp)
	for i, ctl := range []string{vc, ac} {
		if ctl == "" {
			continue
		}
		if _, err := player.Setup(rtspMergeJoin(base, ctl), 2*i); err != nil {
			return err
		}
	}
	return player.Play(base)
}

// mergeClientsAttach 依次加入正常观众、一个之后会主动断开的观众和一个慢观众，
// 返回正常观众、断开中途观众的函数和关闭慢观众的函数。
func mergeClientsAttach(ctx context.Context, srv harness.Server) (healthy []*rtspMergeViewer, drop context.CancelFunc, closeSlow func(), err error) {
	for range mergeClientsHealthy {
		v, err := rtspMergePlay(ctx, srv)
		if err != nil {
			return nil, nil, nil, err
		}
		healthy = append(healthy, v)
	}
	dropCtx, drop := context.WithCancel(ctx)
	if _, err := rtspMergePlay(dropCtx, srv); err != nil {
		drop()
		return nil, nil, nil, err
	}
	closeSlow, err = mergeStallJoin(srv, 0)
	if err != nil {
		drop()
		return nil, nil, nil, err
	}
	return healthy, drop, closeSlow, nil
}

// mergeClientsRecycle 先后断开中途观众和慢观众，记录观众数随之回收的结果。
func mergeClientsRecycle(t *testing.T, srv harness.Server, begin time.Time, drop context.CancelFunc, closeSlow func()) map[string]any {
	out := map[string]any{}
	shellWaitFor(t, "五个观众都已登记", func() bool { return mergeClientsReaders(t, srv) == float64(5) })
	out["readers_all"] = 5
	<-time.After(time.Until(begin.Add(mergeClientsDropAfter)))
	drop()
	shellWaitFor(t, "中途断开的观众已回收", func() bool { return mergeClientsReaders(t, srv) == float64(4) })
	out["readers_after_drop"] = 4
	closeSlow()
	shellWaitFor(t, "慢观众已回收", func() bool { return mergeClientsReaders(t, srv) == float64(3) })
	out["readers_after_slow"] = 3
	return out
}

// TestRTSPMergeClients 覆盖多观众并发播放、慢观众和中途断开：
// 三个正常观众收到的音视频序号连续、时间戳不回退，不受慢观众和中途断开的影响；
// 观众数随连接增减变化，慢观众关闭后回收，服务进程始终存活。
func TestRTSPMergeClients(t *testing.T) {
	cfg := []harness.ConfigOverlay{hlsOverlay("general", "mergeWriteMS", "100")}
	c := harness.NewCase(t, harness.CaseOptions{NeedsLocal: true, Mutates: "多观众并发、慢观众与中途断开", Start: harness.StartOptions{ExtraOverlays: cfg}})
	c.Doc("多观众", func(srv harness.Server) (any, error) {
		ctx, cancel := context.WithTimeout(t.Context(), mergeClientsTotal+rtspMergeDeadline)
		defer cancel()
		pusher, _, done, err := rtspMergeStartPush(ctx, srv, mergeClientsTotal, true)
		if err != nil {
			return nil, err
		}
		if err := rtspMergeWaitOnline(ctx, srv); err != nil {
			return nil, err
		}
		begin := time.Now()
		healthy, drop, closeSlow, err := mergeClientsAttach(ctx, srv)
		if err != nil {
			return nil, err
		}
		defer drop()
		out := mergeClientsRecycle(t, srv, begin, drop, closeSlow)
		<-time.After(time.Until(begin.Add(mergeClientsTotal - 2*rtspMergeTick)))
		end := time.Now()
		cancel()
		if err := <-done; err != nil {
			return nil, err
		}
		complete := []bool{}
		for _, v := range healthy {
			complete = append(complete, rtspMergeAnalyze(pusher, v.snapshot(), begin.Add(rtspMergeSettle), end).Complete)
		}
		out["healthy_complete"] = complete
		out["alive"] = srv.Alive() == nil
		return out, nil
	})
}
