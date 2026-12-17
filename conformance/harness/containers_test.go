package harness

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeDocker 记录最后一次调用参数，供简单删除断言。
type fakeDocker struct {
	lastArgs []string
	err      error
}

// Run 模拟 docker 子命令并记录参数。
func (f *fakeDocker) Run(args ...string) ([]byte, error) {
	f.lastArgs = append([]string(nil), args...)
	if f.err != nil {
		return nil, f.err
	}
	return []byte("ok"), nil
}

// scriptedDocker 按顺序返回预设结果并记录每次调用的完整参数列表。
type scriptedDocker struct {
	mu      sync.Mutex
	calls   [][]string
	outputs [][]byte
	errs    []error
	callIdx int
}

// Run 依次回放预设输出；超出脚本长度时返回零值成功。
func (s *scriptedDocker) Run(args ...string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, append([]string(nil), args...))
	idx := s.callIdx
	s.callIdx++
	var out []byte
	var err error
	if idx < len(s.outputs) {
		out = s.outputs[idx]
	}
	if idx < len(s.errs) {
		err = s.errs[idx]
	}
	return out, err
}

// Calls 返回已记录调用参数的副本，便于断言顺序与内容。
func (s *scriptedDocker) Calls() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([][]string, len(s.calls))
	for i, c := range s.calls {
		out[i] = append([]string(nil), c...)
	}
	return out
}

// assertRegistryEmpty 断言进程内容器登记表当前为空。
func assertRegistryEmpty(t *testing.T) {
	t.Helper()
	if len(ownedContainerIDs()) != 0 {
		t.Fatalf("登记表应为空，实际 %v", ownedContainerIDs())
	}
}

// TestRegisterContainer_ignoresBlankID 空或纯空白 id 不应写入登记表。
func TestRegisterContainer_ignoresBlankID(t *testing.T) {
	assertRegistryEmpty(t)
	t.Cleanup(func() {
		for _, id := range ownedContainerIDs() {
			unregisterContainer(id)
		}
	})
	registerContainer("")
	registerContainer("  ")
	assertRegistryEmpty(t)
}

// TestRegisterContainer_concurrent 并发登记与反登记不应数据竞争，且结束后登记表为空。
func TestRegisterContainer_concurrent(t *testing.T) {
	var wg sync.WaitGroup
	ids := make([]string, 16)
	for i := range 16 {
		ids[i] = "cid-" + strconv.Itoa(i)
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			registerContainer(id)
			unregisterContainer(id)
		}(ids[i])
	}
	wg.Wait()
	assertRegistryEmpty(t)
}

// TestRemoveContainers_callsDockerRm 删除时应带上 -f 与全部 id。
func TestRemoveContainers_callsDockerRm(t *testing.T) {
	fake := &fakeDocker{}
	want := []string{"rm", "-f", "aaa", "bbb"}
	if err := removeContainers(fake, []string{"aaa", "bbb"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fake.lastArgs, want) {
		t.Fatalf("args=%v want %v", fake.lastArgs, want)
	}
}

// TestRemoveContainers_propagatesError runner 失败时错误应向上返回。
func TestRemoveContainers_propagatesError(t *testing.T) {
	want := errors.New("boom")
	fake := &fakeDocker{err: want}
	err := removeContainers(fake, []string{"x"})
	if !errors.Is(err, want) {
		t.Fatalf("err=%v", err)
	}
}

// TestRemoveOwnContainers_removesOnlyOwn 只删登记容器，成功后登记表清空且不调用 ps。
func TestRemoveOwnContainers_removesOnlyOwn(t *testing.T) {
	assertRegistryEmpty(t)
	registerContainer("aaa")
	registerContainer("bbb")
	fake := &scriptedDocker{}
	if err := removeOwnWith(fake); err != nil {
		t.Fatal(err)
	}
	calls := fake.Calls()
	if len(calls) != 1 {
		t.Fatalf("调用次数=%d want 1", len(calls))
	}
	want := []string{"rm", "-f", "aaa", "bbb"}
	got := append([]string(nil), calls[0]...)
	slices.Sort(got[2:])
	slices.Sort(want[2:])
	if !slices.Equal(got, want) {
		t.Fatalf("args=%v want %v", calls[0], want)
	}
	assertRegistryEmpty(t)
}

// TestRemoveOwnContainers_keepsIdsOnError runner 失败时 id 应保留供重试。
func TestRemoveOwnContainers_keepsIdsOnError(t *testing.T) {
	registerContainer("keep-me")
	t.Cleanup(func() { unregisterContainer("keep-me") })
	fake := &fakeDocker{err: errors.New("rm failed")}
	err := removeOwnWith(fake)
	if err == nil {
		t.Fatal("应返回错误")
	}
	if !slices.Contains(ownedContainerIDs(), "keep-me") {
		t.Fatal("失败时不应反登记")
	}
}

// TestRemoveOwnContainers_noneRegistered 登记表为空时不应调用 runner。
func TestRemoveOwnContainers_noneRegistered(t *testing.T) {
	assertRegistryEmpty(t)
	fake := &scriptedDocker{}
	if err := removeOwnWith(fake); err != nil {
		t.Fatal(err)
	}
	if len(fake.Calls()) != 0 {
		t.Fatalf("不应调用 docker: %v", fake.Calls())
	}
}

// dockerPSStaleFormat 返回 cleanupStaleWith 期望的 ps --format 字符串（含真实制表符）。
func dockerPSStaleFormat() string {
	return "{{.ID}}\t{{.Label \"" + DockerLabelCreated + "\"}}"
}

// TestCleanupStaleWith_removesOnlyStale 过期与非法时间戳应删除，未过期的不删。
func TestCleanupStaleWith_removesOnlyStale(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	maxAge := time.Hour
	cutoff := now.Add(-maxAge).Unix()
	psOut := strings.Join([]string{
		"stale1\t" + strconv.FormatInt(cutoff-1, 10),
		"fresh\t" + strconv.FormatInt(cutoff+100, 10),
		"bad\txyz",
		"stale2\t" + strconv.FormatInt(cutoff-50, 10),
	}, "\n") + "\n"
	fake := &scriptedDocker{outputs: [][]byte{[]byte(psOut)}}
	if err := cleanupStaleWith(fake, now, maxAge); err != nil {
		t.Fatal(err)
	}
	calls := fake.Calls()
	if len(calls) != 2 {
		t.Fatalf("调用次数=%d", len(calls))
	}
	wantPS := []string{"ps", "-a", "--filter", "label=" + DockerLabelKey + "=" + DockerLabelValue, "--format", dockerPSStaleFormat()}
	if !slices.Equal(calls[0], wantPS) {
		t.Fatalf("ps args=%v want %v", calls[0], wantPS)
	}
	rmArgs := calls[1]
	if rmArgs[0] != "rm" || rmArgs[1] != "-f" {
		t.Fatalf("rm args=%v", rmArgs)
	}
	rmIDs := rmArgs[2:]
	slices.Sort(rmIDs)
	wantRM := []string{"bad", "stale1", "stale2"}
	if !slices.Equal(rmIDs, wantRM) {
		t.Fatalf("删除 id=%v want %v", rmIDs, wantRM)
	}
}

// TestCleanupStaleWith_allFresh 全部未过期时只调用 ps，不调用 rm。
func TestCleanupStaleWith_allFresh(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	maxAge := time.Hour
	cutoff := now.Add(-maxAge).Unix()
	psOut := "ok\t" + strconv.FormatInt(cutoff+10, 10) + "\n"
	fake := &scriptedDocker{outputs: [][]byte{[]byte(psOut)}}
	if err := cleanupStaleWith(fake, now, maxAge); err != nil {
		t.Fatal(err)
	}
	if len(fake.Calls()) != 1 {
		t.Fatalf("应只有一次 ps: %v", fake.Calls())
	}
}

// TestCleanupStaleWith_psError ps 失败时不应调用 rm。
func TestCleanupStaleWith_psError(t *testing.T) {
	fake := &scriptedDocker{errs: []error{errors.New("ps down")}}
	err := cleanupStaleWith(fake, time.Now(), time.Hour)
	if err == nil {
		t.Fatal("应返回错误")
	}
	if len(fake.Calls()) != 1 {
		t.Fatalf("calls=%v", fake.Calls())
	}
}

// TestCleanupStaleWith_rmError rm 失败时应返回错误。
func TestCleanupStaleWith_rmError(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	psOut := "old\t1\n"
	fake := &scriptedDocker{
		outputs: [][]byte{[]byte(psOut)},
		errs:    []error{nil, errors.New("rm fail")},
	}
	if err := cleanupStaleWith(fake, now, time.Hour); err == nil {
		t.Fatal("应返回错误")
	}
}

// TestSelectStaleContainers 表驱动验证过期容器筛选，含空输出与精确切片比较。
func TestSelectStaleContainers(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	maxAge := time.Hour
	cutoff := now.Add(-maxAge).Unix()
	cases := []struct {
		name  string
		input string
		want  []string
	}{
		{name: "empty", input: "", want: nil},
		{name: "时间戳恰好等于截止点不算过期", input: "edge\t" + strconv.FormatInt(cutoff, 10), want: nil},
		{name: "时间戳比截止点早一秒算过期", input: "edge\t" + strconv.FormatInt(cutoff-1, 10), want: []string{"edge"}},
		{name: "没有制表符的行被跳过", input: "justid\nkeep\t" + strconv.FormatInt(cutoff-1, 10), want: []string{"keep"}},
		{name: "空行和首尾空白被忽略", input: "\n  \n old\t" + strconv.FormatInt(cutoff-5, 10) + " \n\n", want: []string{"old"}},
		{name: "mixed", input: strings.Join([]string{
			"old\t" + strconv.FormatInt(cutoff-10, 10),
			"fresh\t" + strconv.FormatInt(cutoff+10, 10),
			"bad\txyz",
			"mix\t" + strconv.FormatInt(cutoff-1, 10),
		}, "\n"), want: []string{"old", "bad", "mix"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := selectStaleContainers(tc.input, now, maxAge)
			slices.Sort(got)
			want := append([]string(nil), tc.want...)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("got=%v want=%v", got, want)
			}
		})
	}
}
