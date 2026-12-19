package harness

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestBlockAt_layout 校验固定偏移下的端口字段与 All 列表形状。
func TestBlockAt_layout(t *testing.T) {
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", t.TempDir())
	p0 := blockAt(0)
	if p0.HTTP != PortRangeStart || p0.SRT != PortRangeStart+100 {
		t.Fatalf("offset0=%+v", p0)
	}
	assertAllSorted(t, p0)

	p5 := blockAt(5)
	base := PortRangeStart + 5*PortBlockSize
	if p5.HTTP != base || p5.RTPProxyRangeStart != base+10 {
		t.Fatalf("offset5=%+v", p5)
	}
	assertAllSorted(t, p5)
}

// assertAllSorted 断言端口列表长度为 80（含 Shell 端口）、严格升序且无重复。
func assertAllSorted(t *testing.T, p Ports) {
	t.Helper()
	all := p.All()
	if len(all) != 80 {
		t.Fatalf("All() 长度=%d want 80 ports=%+v", len(all), p)
	}
	for i := 1; i < len(all); i++ {
		if all[i] <= all[i-1] {
			t.Fatalf("未严格升序: %v", all)
		}
	}
}

// TestBlockAt_allInsideRange 断言 107 个块的端口均在区间内且两两不交。
func TestBlockAt_allInsideRange(t *testing.T) {
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", t.TempDir())
	seen := make(map[int]int)
	for off := 0; off < portBlockCount; off++ {
		p := blockAt(off)
		for _, port := range p.All() {
			if port < PortRangeStart || port >= PortRangeEnd {
				t.Fatalf("端口 %d 超出 [%d,%d) offset=%d", port, PortRangeStart, PortRangeEnd, off)
			}
			if prev, ok := seen[port]; ok {
				t.Fatalf("端口 %d 同时属于块 %d 与 %d", port, prev, off)
			}
			seen[port] = off
		}
	}
}

// TestReservePorts_wrapsWithinScan 起始偏移靠近末尾且仅中间块可用时，取模扫描应选中该块并写入下一偏移。
func TestReservePorts_wrapsWithinScan(t *testing.T) {
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", t.TempDir())
	start := portBlockCount - 2
	if err := writeBlockOffset(start); err != nil {
		t.Fatal(err)
	}
	const wantBlock = 2
	p, err := reservePortsWith(func(candidate Ports) bool {
		return candidate.BlockOffset == wantBlock
	}, func(Ports) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if p.BlockOffset != wantBlock {
		t.Fatalf("BlockOffset=%d want %d", p.BlockOffset, wantBlock)
	}
	n, err := readBlockOffset()
	if err != nil || n != wantBlock+1 {
		t.Fatalf("偏移文件=%d err=%v want %d", n, err, wantBlock+1)
	}
}

// TestReservePorts_wrapsAround 连续分配应从最后一块回到偏移 0，且不占用 conformance 端口区间。
func TestReservePorts_wrapsAround(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", dir)
	last := portBlockCount - 1
	if err := writeBlockOffset(last); err != nil {
		t.Fatal(err)
	}
	probe := func(Ports) bool { return true }
	bind := func(Ports) error { return nil }
	p1, err := reservePortsWith(probe, bind)
	if err != nil {
		t.Fatal(err)
	}
	if p1.BlockOffset != last {
		t.Fatalf("第一次 offset=%d want %d", p1.BlockOffset, last)
	}
	p2, err := reservePortsWith(probe, bind)
	if err != nil {
		t.Fatal(err)
	}
	if p2.BlockOffset != 0 {
		t.Fatalf("第二次 offset=%d want 0", p2.BlockOffset)
	}
	n, err := readBlockOffset()
	if err != nil || n != 1 {
		t.Fatalf("偏移文件=%d err=%v want 1", n, err)
	}
}

// TestReservePorts_skipsBusyBlocks probe 跳过前三个块时应选中块 3 并把偏移写成 4。
func TestReservePorts_skipsBusyBlocks(t *testing.T) {
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", t.TempDir())
	if err := writeBlockOffset(0); err != nil {
		t.Fatal(err)
	}
	probe := func(p Ports) bool {
		return p.BlockOffset >= 3
	}
	p, err := reservePortsWith(probe, func(Ports) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if p.BlockOffset != 3 {
		t.Fatalf("offset=%d want 3", p.BlockOffset)
	}
	n, err := readBlockOffset()
	if err != nil || n != 4 {
		t.Fatalf("偏移=%d err=%v want 4", n, err)
	}
}

// TestReservePorts_allBusy 全部块被 probe 判忙时不应调用 bind，且 probe 恰好扫一整圈。
func TestReservePorts_allBusy(t *testing.T) {
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", t.TempDir())
	probeCalls := 0
	probe := func(Ports) bool {
		probeCalls++
		return false
	}
	bindCalls := 0
	_, err := reservePortsWith(probe, func(Ports) error {
		bindCalls++
		return nil
	})
	if err == nil {
		t.Fatal("应返回错误")
	}
	if probeCalls != portBlockCount {
		t.Fatalf("probe 调用=%d want %d", probeCalls, portBlockCount)
	}
	if bindCalls != 0 {
		t.Fatalf("bind 不应被调用，实际 %d", bindCalls)
	}
}

// TestReservePorts_longBusyRunStillFindsBlock 前 40 个块 busy 时仍应找到块 40，不触发 bind 预算耗尽。
func TestReservePorts_longBusyRunStillFindsBlock(t *testing.T) {
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", t.TempDir())
	probe := func(p Ports) bool {
		return p.BlockOffset >= 40
	}
	p, err := reservePortsWith(probe, func(Ports) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if p.BlockOffset != 40 {
		t.Fatalf("offset=%d want 40", p.BlockOffset)
	}
}

// TestReservePorts_retryOnUnavailable 验证 bind 对 ErrPortUnavailable 的重试与其它错误的立即失败。
func TestReservePorts_retryOnUnavailable(t *testing.T) {
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", t.TempDir())
	if err := writeBlockOffset(0); err != nil {
		t.Fatal(err)
	}
	var calls int
	var offsets []int
	_, err := reservePortsWith(func(Ports) bool { return true }, func(p Ports) error {
		calls++
		offsets = append(offsets, p.BlockOffset)
		if calls < 3 {
			return fmt.Errorf("模拟占用: %w", ErrPortUnavailable)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatalf("bind 调用次数=%d", calls)
	}
	if len(uniqueInts(offsets)) != 3 {
		t.Fatalf("三次块应互不相同 offsets=%v", offsets)
	}
	testReservePorts_fatalBindStopsEarly(t)
}

// testReservePorts_fatalBindStopsEarly 断言 bind 返回非哨兵错误时立即失败且只调用一次。
func testReservePorts_fatalBindStopsEarly(t *testing.T) {
	t.Helper()
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", t.TempDir())
	if err := writeBlockOffset(0); err != nil {
		t.Fatal(err)
	}
	fatalCalls := 0
	_, err := reservePortsWith(func(Ports) bool { return true }, func(Ports) error {
		fatalCalls++
		return fmt.Errorf("致命错误")
	})
	if err == nil {
		t.Fatal("应返回错误")
	}
	if fatalCalls != 1 {
		t.Fatalf("非 ErrPortUnavailable 应只调用 1 次，实际 %d", fatalCalls)
	}
}

// TestReservePorts_bindExhaustedMessage 扫完一圈仅少数块 bind 失败时，错误文案应反映实际 bind 次数。
func TestReservePorts_bindExhaustedMessage(t *testing.T) {
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", t.TempDir())
	if err := writeBlockOffset(0); err != nil {
		t.Fatal(err)
	}
	bindCalls := 0
	_, err := reservePortsWith(func(p Ports) bool {
		return p.BlockOffset < 2
	}, func(Ports) error {
		bindCalls++
		return fmt.Errorf("x: %w", ErrPortUnavailable)
	})
	if err == nil {
		t.Fatal("应返回错误")
	}
	if bindCalls != 2 {
		t.Fatalf("bind 调用=%d want 2", bindCalls)
	}
	if !strings.Contains(err.Error(), "2 次") {
		t.Fatalf("错误应含实际 bind 次数: %v", err)
	}
	if !errors.Is(err, ErrPortUnavailable) {
		t.Fatalf("errors.Is 失败: %v", err)
	}
}

// TestReservePorts_lockDirUnusable 锁目录的位置被普通文件占了、建不出来时直接报错，不探测也不绑定端口。
func TestReservePorts_lockDirUnusable(t *testing.T) {
	occupied := filepath.Join(t.TempDir(), "occupied")
	if err := os.WriteFile(occupied, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", filepath.Join(occupied, "sub"))
	called := false
	_, err := reservePortsWith(func(Ports) bool {
		called = true
		return true
	}, func(Ports) error {
		called = true
		return nil
	})
	if err == nil {
		t.Fatal("锁目录建不出来，应当报错")
	}
	if called {
		t.Error("拿不到锁就不该探测或绑定端口")
	}
}

// TestReservePorts_offsetFileUnreadable 偏移文件读不了（这里让它是个目录）时直接报错，已经拿到的端口锁照常释放。
func TestReservePorts_offsetFileUnreadable(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", dir)
	if err := os.Mkdir(filepath.Join(dir, "block.offset"), 0o700); err != nil {
		t.Fatal(err)
	}
	called := false
	_, err := reservePortsWith(func(Ports) bool {
		called = true
		return true
	}, func(Ports) error {
		called = true
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "读取端口偏移") {
		t.Fatalf("错误 = %v，期望读取端口偏移失败", err)
	}
	if called {
		t.Error("读不到偏移就不该探测或绑定端口")
	}
	if _, statErr := os.Stat(filepath.Join(dir, "allocator.lock")); !os.IsNotExist(statErr) {
		t.Errorf("出错返回后端口锁应已释放: %v", statErr)
	}
}

// replaceLockWithDir 把端口锁文件换成同名目录，让随后的释放因为读不了锁文件而失败。
func replaceLockWithDir(t *testing.T, dir string) {
	t.Helper()
	lock := filepath.Join(dir, "allocator.lock")
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lock, 0o700); err != nil {
		t.Fatal(err)
	}
}

// TestReservePorts_releaseFailureIsReported 端口锁释放失败（在 bind 里把锁文件换成目录）时：
// 分配成功也要把释放错误交给调用方；分配本身失败时两个错误都保留，释放错误不能盖掉分配错误。
func TestReservePorts_releaseFailureIsReported(t *testing.T) {
	t.Run("分配成功", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", dir)
		_, err := reservePortsWith(func(Ports) bool { return true }, func(Ports) error {
			replaceLockWithDir(t, dir)
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "释放端口锁") {
			t.Fatalf("错误 = %v，期望带“释放端口锁”", err)
		}
	})
	t.Run("分配失败", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", dir)
		bindErr := errors.New("绑定失败")
		_, err := reservePortsWith(func(Ports) bool { return true }, func(Ports) error {
			replaceLockWithDir(t, dir)
			return bindErr
		})
		if !errors.Is(err, bindErr) || !strings.Contains(err.Error(), "释放端口锁") {
			t.Fatalf("错误 = %v，期望同时带绑定错误和“释放端口锁”", err)
		}
	})
}

// TestReservePorts_bindBudget bind 连续返回 ErrPortUnavailable 时恰好尝试 PortReserveMaxTries 次。
func TestReservePorts_bindBudget(t *testing.T) {
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", t.TempDir())
	calls := 0
	_, err := reservePortsWith(func(Ports) bool { return true }, func(Ports) error {
		calls++
		return ErrPortUnavailable
	})
	if err == nil {
		t.Fatal("应返回错误")
	}
	if calls != PortReserveMaxTries {
		t.Fatalf("bind 调用=%d want %d", calls, PortReserveMaxTries)
	}
	if !errors.Is(err, ErrPortUnavailable) {
		t.Fatalf("errors.Is 失败: %v", err)
	}
}

// TestReservePorts_concurrent 多 goroutine 同时分配应得到互不相同的块。
func TestReservePorts_concurrent(t *testing.T) {
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", t.TempDir())
	var wg sync.WaitGroup
	results := make(chan int, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := reservePortsWith(func(Ports) bool { return true }, func(Ports) error {
				time.Sleep(20 * time.Millisecond) // 模拟 docker create 耗时，非等待测试结果
				return nil
			})
			if err != nil {
				t.Errorf("reservePortsWith: %v", err)
				return
			}
			results <- p.BlockOffset
		}()
	}
	wg.Wait()
	close(results)
	var got []int
	for off := range results {
		got = append(got, off)
	}
	if len(got) != 8 {
		t.Fatalf("成功次数=%d", len(got))
	}
	if len(uniqueInts(got)) != 8 {
		t.Fatalf("块应互不重复: %v", got)
	}
}

// pickPortFreeOnBoth 最多尝试 50 次，选出一个在 TCP 与 UDP 上都能立刻绑定的端口号。
// 两协议端口空间相互独立，只拿系统分配的 TCP 口再去绑 UDP 时，常因「该号已被 UDP 占用」失败；
// 本辅助在同一轮里双绑成功后再交给探测用例，减少把环境偶发当成被测逻辑错误。
func pickPortFreeOnBoth(t *testing.T) (tcpLn net.Listener, udpPc net.PacketConn, port int) {
	t.Helper()
	const maxPickTries = 50
	var lastErr error
	for range maxPickTries {
		ln, err := net.Listen("tcp", "0.0.0.0:0")
		if err != nil {
			lastErr = err
			continue
		}
		p := ln.Addr().(*net.TCPAddr).Port
		pc, err := net.ListenPacket("udp", fmt.Sprintf("0.0.0.0:%d", p))
		if err != nil {
			if cerr := ln.Close(); cerr != nil {
				t.Fatalf("关闭试探 TCP: %v", cerr)
			}
			lastErr = err
			continue
		}
		return ln, pc, p
	}
	t.Fatalf("%d 次内未找到 TCP/UDP 均空闲的端口: %v", maxPickTries, lastErr)
	return nil, nil, 0
}

// probePortFreeWithin 在超时到达前每 2ms 调用一次 probePortFree，一旦成功返回 true。
// 用于关掉一种协议监听后等待端口重新可探测：其间别的进程可能抢到同一端口，属测试环境竞争，
// 不是被测代码行为；属于轮询加超时，不是固定 Sleep 等结果。
func probePortFreeWithin(port int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := probePortFree(port); err == nil {
			return true
		}
		time.Sleep(2 * time.Millisecond)
	}
	return probePortFree(port) == nil
}

// TestProbePortFree_tcpOccupied 验证仅 TCP 占用时 probePortFree 必须报含 TCP 的错误，释放后必须探测通过。
// 外层最多 50 轮重选端口：释放另一种协议监听到再次探测之间，别的进程可能占用同一端口，这是测试环境竞争，
// 不是被测 probePortFree 的语义。每一轮都按上述条件完整断言，50 轮仍达不到才失败，未放宽断言。
// 释放后用 probePortFreeWithin（2ms 间隔、2 秒超时）轮询等待可探测，不用固定 Sleep 代替断言。
func TestProbePortFree_tcpOccupied(t *testing.T) {
	const maxTries = 50
	var lastErr error
	for range maxTries {
		tcpLn, udpPc, port := pickPortFreeOnBoth(t)
		if cerr := udpPc.Close(); cerr != nil {
			t.Fatal(cerr)
		}
		err := probePortFree(port)
		if err == nil || !strings.Contains(err.Error(), "TCP") {
			lastErr = err
			if cerr := tcpLn.Close(); cerr != nil {
				t.Fatal(cerr)
			}
			continue
		}
		if cerr := tcpLn.Close(); cerr != nil {
			t.Fatal(cerr)
		}
		if probePortFreeWithin(port, 2*time.Second) {
			return
		}
		lastErr = probePortFree(port)
	}
	t.Fatalf("%d 次内未能完成 TCP 占用探测: %v", maxTries, lastErr)
}

// TestProbePortFree_udpOccupied 验证仅 UDP 占用时 probePortFree 必须报含 UDP 的错误，释放后必须探测通过。
// 外层最多 50 轮重选端口，原因同 TestProbePortFree_tcpOccupied：端口可能被其它进程抢走，属环境竞争而非被测行为。
// 每轮完整断言（须见 UDP 错误、释放后须成功）；50 轮都失败才 Fatal。释放后用 probePortFreeWithin 轮询（2ms、2s 上限）。
func TestProbePortFree_udpOccupied(t *testing.T) {
	const maxTries = 50
	var lastErr error
	for range maxTries {
		tcpLn, udpPc, port := pickPortFreeOnBoth(t)
		if cerr := tcpLn.Close(); cerr != nil {
			t.Fatal(cerr)
		}
		err := probePortFree(port)
		if err != nil && strings.Contains(err.Error(), "UDP") {
			if cerr := udpPc.Close(); cerr != nil {
				t.Fatal(cerr)
			}
			if probePortFreeWithin(port, 2*time.Second) {
				return
			}
			continue
		}
		lastErr = err
		if cerr := udpPc.Close(); cerr != nil {
			t.Fatal(cerr)
		}
	}
	t.Fatalf("%d 次内未能在 UDP 占用时得到 UDP 错误: %v", maxTries, lastErr)
}

// TestProbeBlock_busyAndFree 验证只填 HTTP 时端口 0 不参与探测：HTTP 被占则 probeBlock 为 false，释放后为 true。
// 外层最多 50 轮重选端口，释放监听到再探测之间可能被其它进程抢端口，属测试环境竞争，不是被测 probeBlock 行为。
// 每轮仍断言占用时为忙、释放后须为闲；50 轮未完成才失败。释放后用 probeBlockWithin（2ms 间隔、2 秒超时）轮询，非固定 Sleep。
func TestProbeBlock_busyAndFree(t *testing.T) {
	const maxTries = 50
	for range maxTries {
		tcpLn, udpPc, port := pickPortFreeOnBoth(t)
		if cerr := udpPc.Close(); cerr != nil {
			t.Fatal(cerr)
		}
		p := Ports{HTTP: port}
		if probeBlock(p) {
			if cerr := tcpLn.Close(); cerr != nil {
				t.Fatal(cerr)
			}
			continue
		}
		if cerr := tcpLn.Close(); cerr != nil {
			t.Fatal(cerr)
		}
		if probeBlockWithin(p, 2*time.Second) {
			return
		}
	}
	t.Fatal("50 次内未完成 busyAndFree 探测")
}

// probeBlockWithin 在超时到达前每 2ms 调用 probeBlock，直到为 true 或超时。
// 关掉占用后等待块重新判闲时，同一端口可能被其它进程占用；用轮询加 2 秒上限应对该竞争，不是固定 Sleep 等结果。
func probeBlockWithin(p Ports, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if probeBlock(p) {
			return true
		}
		time.Sleep(2 * time.Millisecond)
	}
	return probeBlock(p)
}

// TestAllocatePorts_smoke 确认 AllocatePorts 与空 bind 的 ReservePorts 等价。
func TestAllocatePorts_smoke(t *testing.T) {
	t.Setenv("ZLM_CONFORMANCE_LOCK_DIR", t.TempDir())
	p, err := AllocatePorts()
	if err != nil {
		t.Fatal(err)
	}
	if p.HTTP == 0 {
		t.Fatal("未分配到端口")
	}
}

// TestErrPortUnavailable_isSentinel 确认哨兵错误可被 errors.Is 识别。
func TestErrPortUnavailable_isSentinel(t *testing.T) {
	wrapped := fmt.Errorf("外层: %w", ErrPortUnavailable)
	if !errors.Is(wrapped, ErrPortUnavailable) {
		t.Fatal("errors.Is 失败")
	}
}

// uniqueInts 返回切片中去重后的元素列表，供重试测试断言块互不重复。
func uniqueInts(v []int) []int {
	m := make(map[int]struct{})
	for _, n := range v {
		m[n] = struct{}{}
	}
	out := make([]int, 0, len(m))
	for n := range m {
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}
