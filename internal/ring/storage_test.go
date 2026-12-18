package ring

import (
	"slices"
	"strings"
	"testing"
)

// gopShape 返回缓存里每个 GOP 的条数，用来断言缓存的形状。
func gopShape[T any](s *storage[T]) []int {
	var out []int
	for _, g := range s.gops {
		out = append(out, len(g))
	}
	return out
}

// writeSeq 按字符串写入：大写字母是关键帧，小写字母是普通帧。
func writeSeq(s *storage[string], seq string) {
	for _, c := range seq {
		isKey := c >= 'A' && c <= 'Z'
		s.write(Item[string]{Data: string(c), Key: isKey})
	}
}

// dataOf 把一组条目的数据拼成字符串，便于断言。
func dataOf(items []Item[string]) string {
	var out []byte
	for _, it := range items {
		out = append(out, it.Data...)
	}
	return string(out)
}

// TestStorage_KeyframeStartsGop 每个关键帧开启一个新的 GOP，普通帧追加到当前 GOP。
func TestStorage_KeyframeStartsGop(t *testing.T) {
	s := newStorage[string](100, 2)
	writeSeq(s, "AbcDe")
	if got := gopShape(s); !slices.Equal(got, []int{3, 2}) {
		t.Fatalf("gop 形状 got %v", got)
	}
	if got := dataOf(s.replay(-1)); got != "AbcDe" {
		t.Fatalf("replay got %q", got)
	}
}

// TestStorage_MaxGopEvictsOldest GOP 个数超过上限时弹出最早的 GOP。
func TestStorage_MaxGopEvictsOldest(t *testing.T) {
	s := newStorage[string](100, 1)
	writeSeq(s, "AbDeF")
	if got := dataOf(s.replay(-1)); got != "F" {
		t.Fatalf("只应剩最后一个 GOP，got %q", got)
	}
	if s.size != 1 {
		t.Fatalf("size got %d", s.size)
	}
}

// TestStorage_MinSizeClamp 缓存条数上限小于 32 时抬到 32。
func TestStorage_MinSizeClamp(t *testing.T) {
	for _, n := range []int{-5, 0, 1, 31} {
		if s := newStorage[string](n, 1); s.maxSize != MinSize {
			t.Errorf("maxSize(%d) got %d", n, s.maxSize)
		}
	}
	if s := newStorage[string](33, 1); s.maxSize != 33 {
		t.Errorf("maxSize 33 got %d", s.maxSize)
	}
}

// TestStorage_ZeroMaxGop GOP 个数上限为 0 时，每来一个关键帧只弹一次，缓存里始终只剩最新的一个 GOP。
func TestStorage_ZeroMaxGop(t *testing.T) {
	s := newStorage[string](100, 0)
	writeSeq(s, "AbCd")
	if got := dataOf(s.replay(-1)); got != "Cd" {
		t.Fatalf("got %q", got)
	}
	if got := gopShape(s); !slices.Equal(got, []int{2}) {
		t.Fatalf("gop 形状 got %v", got)
	}
}

// TestStorage_OverflowEvictsOldGop 总条数超过上限时先弹最早的 GOP，直到不超限。
func TestStorage_OverflowEvictsOldGop(t *testing.T) {
	s := newStorage[string](32, 10)
	writeSeq(s, "A"+strings.Repeat("a", 20)) // 第一个 GOP 21 条
	writeSeq(s, "B"+strings.Repeat("b", 5))  // 第二个 GOP 6 条，共 27
	if s.size != 27 {
		t.Fatalf("size got %d", s.size)
	}
	writeSeq(s, strings.Repeat("c", 6)) // 第 33 条触发溢出，弹掉第一个 GOP
	if got := gopShape(s); !slices.Equal(got, []int{12}) {
		t.Fatalf("gop 形状 got %v", got)
	}
	if s.size != 12 {
		t.Fatalf("size got %d", s.size)
	}
}

// TestStorage_OverflowClearsAll 只剩一个 GOP 还超限时，清空全部缓存。
func TestStorage_OverflowClearsAll(t *testing.T) {
	s := newStorage[string](32, 10)
	writeSeq(s, "A"+strings.Repeat("a", 31)) // 恰好 32 条，不溢出
	if s.size != 32 {
		t.Fatalf("size got %d", s.size)
	}
	writeSeq(s, "a") // 第 33 条
	if s.size != 0 || len(s.replay(-1)) != 0 {
		t.Fatalf("应清空，size=%d", s.size)
	}
}

// TestStorage_NoKeyframeAfterClearNotCached 清空后没等到关键帧之前，普通帧不进缓存；关键帧一来恢复缓存。
func TestStorage_NoKeyframeAfterClearNotCached(t *testing.T) {
	s := newStorage[string](32, 10)
	writeSeq(s, "A"+strings.Repeat("a", 32)) // 溢出清空，started 仍为真
	writeSeq(s, "bc")
	if s.size != 0 {
		t.Fatalf("没有关键帧不应缓存，size=%d", s.size)
	}
	writeSeq(s, "Dx")
	if got := dataOf(s.replay(-1)); got != "Dx" {
		t.Fatalf("got %q", got)
	}
}

// TestStorage_BeforeFirstKeyframeCached 一路流还没出现过关键帧时（比如纯音频），普通帧照常进缓存。
func TestStorage_BeforeFirstKeyframeCached(t *testing.T) {
	s := newStorage[string](32, 1)
	writeSeq(s, "ab")
	if got := dataOf(s.replay(-1)); got != "ab" {
		t.Fatalf("got %q", got)
	}
}

// TestStorage_ClearIdempotent 重复清空没有副作用，清空后缓存是一个空 GOP。
func TestStorage_ClearIdempotent(t *testing.T) {
	s := newStorage[string](32, 2)
	writeSeq(s, "Ab")
	s.clear()
	s.clear()
	if s.size != 0 || !slices.Equal(gopShape(s), []int{0}) {
		t.Fatalf("size=%d shape=%v", s.size, gopShape(s))
	}
}

// TestStorage_ReplayLimit replay 只取最后 N 个 GOP；0 表示不取，负数表示全部。
func TestStorage_ReplayLimit(t *testing.T) {
	s := newStorage[string](100, 5)
	writeSeq(s, "AbCdEf")
	for n, want := range map[int]string{-1: "AbCdEf", 1: "Ef", 2: "CdEf", 3: "AbCdEf", 9: "AbCdEf", 0: ""} {
		if got := dataOf(s.replay(n)); got != want {
			t.Errorf("replay(%d) got %q want %q", n, got, want)
		}
	}
}

// TestStorage_ReplayAfterClearHasEmptyLastGop 清空后缓存里只有一个空 GOP，最后 1 个 GOP 就是空的。
func TestStorage_ReplayAfterClearHasEmptyLastGop(t *testing.T) {
	s := newStorage[string](100, 5)
	writeSeq(s, "Ab")
	s.clear()
	if got := s.replay(1); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}
