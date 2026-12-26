package rtmpmedia

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// racePublishers 是并发争用用例里同时拿到同名流写入权的推流者个数。
const racePublishers = 8

// feedErr 和 feed 一样写入元数据和一组媒体包，但把第一个错误返回给调用方而不是让测试直接失败：
// 争用用例里被淘汰的那一路写入就是要得到错误，并发时也不能在别的 goroutine 里调用 t.Fatal。
func feedErr(pub rtmp.Publisher) error {
	if err := pub.SetMetaData(wireMeta()); err != nil {
		return err
	}
	for _, p := range testPackets() {
		if err := pub.WritePacket(p); err != nil {
			return err
		}
	}
	return nil
}

// publishN 让 n 个推流者先后拿到同一个流名的写入权（此时谁也没登记，所以都能拿到）。
func publishN(t *testing.T, reg *Registry, stream string, n int) []rtmp.Publisher {
	t.Helper()
	pubs := make([]rtmp.Publisher, n)
	for i := range pubs {
		p, err := reg.Publish(t.Context(), testInfo(stream), testPeer(nil))
		if err != nil {
			t.Fatalf("第 %d 个推流者拿写入权失败: %v", i, err)
		}
		pubs[i] = p
	}
	return pubs
}

// TestRegistry_registerConflictKicksLaterPublisher 两个推流者都拿到写入权之后，谁先把元数据和媒体包写齐谁登记，
// 后登记的那一路在登记那次写入就得到「媒体源已存在」的错误（推流连接随之断开），之后再写也一直是这个错误；
// 播放端和全局媒体源表看到的始终是先登记的那一路，后登记的那一路收尾也不会动先登记的。
func TestRegistry_registerConflictKicksLaterPublisher(t *testing.T) {
	t.Parallel()
	for _, winner := range []int{0, 1} {
		t.Run(fmt.Sprintf("winner%d", winner), func(t *testing.T) {
			t.Parallel()
			reg, mr := newMediaRegistry(testConfig())
			pubs := publishN(t, reg, "race", 2)
			win, lose := pubs[winner], pubs[1-winner]
			feed(t, win)
			if err := feedErr(lose); !errors.Is(err, errSourceExists) {
				t.Fatalf("后登记的推流者应该得到 errSourceExists，得到 %v", err)
			}
			if err := lose.WritePacket(testPackets()[0]); !errors.Is(err, errSourceExists) {
				t.Fatalf("被淘汰之后再写仍应得到 errSourceExists，得到 %v", err)
			}
			wantStream := win.(*Publisher).stream
			if got := reg.lookup(wantStream.key); got != wantStream {
				t.Fatalf("登记表里应该仍是先登记的那一路，得到 %p 期望 %p", got, wantStream)
			}
			src, err := reg.FindSource(t.Context(), testInfo("race"), testPeer(nil))
			if err != nil || src.(*Stream) != wantStream {
				t.Fatalf("播放端应该拿到先登记的那一路，得到 %v %v", src, err)
			}
			if got := mr.List("", "", "", ""); len(got) != 1 {
				t.Fatalf("全局媒体源表里应该只有一路流，得到 %d 路", len(got))
			}
			if err := win.WritePacket(testPackets()[4]); err != nil {
				t.Fatalf("先登记的那一路应该照常写入: %v", err)
			}
			lose.Stop(0)
			if reg.lookup(wantStream.key) != wantStream || len(mr.List("", "", "", "")) != 1 {
				t.Fatal("被淘汰的推流者收尾不应该影响先登记的那一路")
			}
			win.Stop(0)
			if reg.lookup(wantStream.key) != nil || len(mr.List("", "", "", "")) != 0 {
				t.Fatal("先登记的推流者收尾之后流应该被注销")
			}
		})
	}
}

// TestRegistry_registerConflictConcurrent 多个推流者同时抢着登记同一个流名：恰好一路成功、其余都得到 errSourceExists，
// 登记表和全局媒体源表里是成功的那一路，没有重复也没有遗漏；配合 -race 检查登记过程里没有数据竞争。
func TestRegistry_registerConflictConcurrent(t *testing.T) {
	t.Parallel()
	reg, mr := newMediaRegistry(testConfig())
	pubs := publishN(t, reg, "storm", racePublishers)
	errs := make([]error, len(pubs))
	var wg sync.WaitGroup
	for i, p := range pubs {
		wg.Go(func() { errs[i] = feedErr(p) })
	}
	wg.Wait()
	winners := -1
	for i, err := range errs {
		switch {
		case err == nil && winners < 0:
			winners = i
		case err == nil:
			t.Fatalf("同时有两路登记成功: %d 和 %d", winners, i)
		case !errors.Is(err, errSourceExists):
			t.Fatalf("第 %d 路得到了意料之外的错误: %v", i, err)
		}
	}
	if winners < 0 {
		t.Fatal("没有任何一路登记成功")
	}
	if got := reg.lookup(pubs[winners].(*Publisher).stream.key); got != pubs[winners].(*Publisher).stream {
		t.Fatal("登记表里的流不是登记成功的那一路")
	}
	if got := mr.List("", "", "", ""); len(got) != 1 || got[0].OriginType() != media.OriginRTMPPush {
		t.Fatalf("全局媒体源表里应该只有成功的那一路 RTMP 推流，得到 %v", got)
	}
	for i, p := range pubs {
		if i != winners {
			p.Stop(time.Hour)
		}
	}
	if reg.lookup(pubs[winners].(*Publisher).stream.key) == nil {
		t.Fatal("被淘汰的推流者收尾之后，成功的那一路被误注销了")
	}
}

// TestRegistry_closeWhileRegistering 在登记回调里立即关流，验证登记收尾不能复活已被关闭的实例。
func TestRegistry_closeWhileRegistering(t *testing.T) {
	reg, mr := newMediaRegistry(testConfig())
	var added, removed int
	cancel := mr.Changed.Subscribe(func(e media.ChangedEvent) {
		if !e.Regist {
			removed++
			return
		}
		added++
		if len(e.Source.JSON(true)["tracks"].([]any)) == 0 {
			t.Error("登记时应能立刻查询当前轨道")
		}
		if !e.Source.Close(true) {
			t.Error("登记时主动关闭应成功")
		}
	})
	defer cancel()
	pub := publishN(t, reg, "closing", 1)[0]
	feed(t, pub)
	pub.Stop(0)
	if added != 1 || removed != 1 || reg.lookup(streamKey(testInfo("closing"))) != nil || len(mr.List("", "", "", "")) != 0 {
		t.Fatalf("登记回调后应只注销一次且不再可见，登记 %d 次，注销 %d 次", added, removed)
	}
}

// TestRegistry_expiryAfterTakeover 模拟旧定时器已启动但在接管完成后才拿到锁，验证它不能摘掉新连接的流。
func TestRegistry_expiryAfterTakeover(t *testing.T) {
	reg, mr := newMediaRegistry(testConfig())
	pub := publishN(t, reg, "resume", 1)[0]
	feed(t, pub)
	stream := pub.(*Publisher).stream
	pub.Stop(time.Hour)
	next := publishN(t, reg, "resume", 1)[0]
	defer next.Stop(0)
	reg.dropIfIdle(stream)
	if reg.lookup(stream.key) != stream || len(mr.List("", "", "", "")) != 1 {
		t.Fatal("旧定时器不能注销已接管的流")
	}
}

// mappedRegistry 让不同输入通过发布回调映射到相同输出名，两种直通模式共用同一个协议组合。
func mappedRegistry(t *testing.T, direct bool) (*Registry, *media.Registry) {
	t.Helper()
	sink := newHookSink(t, func(string) (int, string) { return 200, `{"code":0,"stream_replace":"dest","enable_hls":false}` })
	reg, mr := muxerRegistry(hookClient(t, sink, nil))
	cfg := reg.cfg()
	cfg.DirectProxy = direct
	reg.cfg = func() Config { return cfg }
	return reg, mr
}

// TestMappedOutputConflict 让不同协议的已有对象占用目标，回收先前登记的源时不能删除占位对象。
func TestMappedOutputConflict(t *testing.T) {
	for _, schema := range []string{media.SchemaRTSP, media.SchemaTS, media.SchemaFMP4, media.SchemaRTMP} {
		t.Run(schema, func(t *testing.T) {
			reg, mr := mappedRegistry(t, schema != media.SchemaRTMP)
			existing := media.NewSource(schema, testInfo("dest").MediaTuple, false, nil)
			if err := mr.Register(existing); err != nil {
				t.Fatal(err)
			}
			pub := publishN(t, reg, "late", 1)[0]
			if err := feedErr(pub); !errors.Is(err, errSourceExists) {
				t.Fatalf("冲突推流未被拒绝 %v", err)
			}
			pub.Stop(time.Hour)
			rows := mr.List("", "", "", "")
			if len(rows) != 1 || rows[0] != existing || reg.lookup(streamKey(testInfo("late"))) != nil || reg.lookup(streamKey(testInfo("dest"))) != nil {
				t.Fatalf("误删已有对象或残留冲突源 %v", rows)
			}
			if !mr.Unregister(existing) {
				t.Fatal("原对象已被误删")
			}
			next := publishN(t, reg, "late", 1)[0]
			feed(t, next)
			next.Stop(0)
			if len(mr.List("", "", "", "")) != 0 {
				t.Fatal("重用目标后未完全注销")
			}
		})
	}
}

// TestMappedOutputConcurrent 八个不同输入并发竞争同一个派生名，再并发回收失败者，四个输出都应属于同一个赢家。
func TestMappedOutputConcurrent(t *testing.T) {
	reg, mr := mappedRegistry(t, true)
	pubs := make([]rtmp.Publisher, racePublishers)
	errs := make([]error, racePublishers)
	var wg sync.WaitGroup
	for i := range pubs {
		pubs[i] = publishN(t, reg, fmt.Sprint("source", i), 1)[0]
	}
	for i, p := range pubs {
		wg.Go(func() { errs[i] = feedErr(p) })
	}
	wg.Wait()
	winner := mappedWinner(t, pubs, errs)
	for _, p := range pubs {
		if p.(*Publisher).stream != winner {
			wg.Go(func() { p.Stop(time.Hour) })
		}
	}
	wg.Wait()
	rows := mr.List("", "", "", "")
	if len(rows) != 4 || reg.lookup(winner.key) != winner {
		t.Fatalf("赢家的源不完整 %v", rows)
	}
	for _, row := range rows {
		if row.OriginURL() != winner.URL() {
			t.Fatalf("混入其他来源 %s", row.OriginURL())
		}
	}
	winner.Stop(0)
	if len(mr.List("", "", "", "")) != 0 {
		t.Fatal("并发回收后残留媒体源")
	}
}

// mappedWinner 核对全部并发写入结果，只接受一个成功者，其余都应因同名冲突失败。
func mappedWinner(t *testing.T, pubs []rtmp.Publisher, errs []error) *Stream {
	t.Helper()
	var winner *Stream
	for i, err := range errs {
		if errors.Is(err, errSourceExists) {
			continue
		}
		if err != nil || winner != nil {
			t.Fatalf("第 %d 路出现错误或重复登记 %v", i, err)
		}
		winner = pubs[i].(*Publisher).stream
	}
	if winner == nil {
		t.Fatal("没有推流成功")
	}
	return winner
}

// TestMixedLateStop 让普通推流碰到已改名的输出。连接晚于新主人退出时，不能因断线续推留下旧流或把新流带走。
func TestMixedLateStop(t *testing.T) {
	reg, mr := mappedRegistry(t, true)
	first := publishN(t, reg, "first", 1)[0]
	feed(t, first)
	opts := first.(*Publisher).stream.option
	opts.StreamReplace = ""
	// 八路都按原名直推，先确认发生派生冲突，再把它们的连接清理推迟到目标被复用之后。
	publish := func() *Publisher {
		pub, err := reg.publish(testInfo("dest"), testPeer(nil), reg.cfg(), opts, "")
		if err != nil {
			t.Fatal(err)
		}
		return pub
	}
	losers := make([]*Publisher, racePublishers)
	for i := range losers {
		losers[i] = publish()
		if err := feedErr(losers[i]); !errors.Is(err, errSourceExists) {
			t.Fatalf("第 %d 个普通推流未被拒绝 %v", i, err)
		}
	}
	if len(mr.List("", "", "", "")) != 4 || reg.lookup(streamKey(testInfo("dest"))) != nil {
		t.Fatal("已改名推流的四个源未保留或普通输入名仍被占用")
	}
	first.Stop(0)
	next := publish()
	feed(t, next)
	var wg sync.WaitGroup
	for _, p := range losers {
		wg.Go(func() { p.Stop(time.Hour) })
	}
	wg.Wait()
	if reg.lookup(next.stream.key) != next.stream || len(mr.List("", "", "", "")) != 4 {
		t.Fatal("冲突方并发退出影响了复用地址的新推流")
	}
	next.Stop(0)
	if len(mr.List("", "", "", "")) != 0 {
		t.Fatal("关流后还有残留输出")
	}
}
