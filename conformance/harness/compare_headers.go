package harness

import (
	"fmt"
	"slices"
	"strings"
)

// headerPair 是配上对的两个头：w 是期望列表里的下标，g 是实际列表里的下标。
type headerPair struct{ w, g int }

// pairHeaders 给两个有序头列表配对：先按小写名字分组，同名头按出现次序一一配对。
// 返回配上的对（按期望列表顺序）、期望里没配上的下标、实际里没配上的下标。
func pairHeaders(want, got []Header) (pairs []headerPair, missing, extra []int) {
	gotByName := make(map[string][]int)
	for i, h := range got {
		key := strings.ToLower(h.Name)
		gotByName[key] = append(gotByName[key], i)
	}
	used := make([]bool, len(got))
	seen := make(map[string]int)
	for i, h := range want {
		key := strings.ToLower(h.Name)
		k := seen[key]
		seen[key]++
		if k >= len(gotByName[key]) {
			missing = append(missing, i)
			continue
		}
		g := gotByName[key][k]
		used[g] = true
		pairs = append(pairs, headerPair{w: i, g: g})
	}
	for i := range got {
		if !used[i] {
			extra = append(extra, i)
		}
	}
	return pairs, missing, extra
}

// headerOccurrences 统计每个小写头名在列表里出现的次数。
func headerOccurrences(h []Header) map[string]int {
	counts := make(map[string]int)
	for _, x := range h {
		counts[strings.ToLower(x.Name)]++
	}
	return counts
}

// diffHeaders 比较两个有序头列表，label 是“响应头”或“请求头”。
// 默认口径（ADR-017 第三条）：头名不分大小写、不比较头与头之间的先后顺序；
// 按小写名字配对，同名头按出现次序配对，配对以后逐字比值，所以删掉第一个头只会报“缺少”，
// 不会把后面每个头都报成不同。strict 为真时再比头名写法和先后顺序，供需要锁死它们的用例使用。
func diffHeaders(label string, want, got []Header, strict bool) []string {
	pairs, missing, extra := pairHeaders(want, got)
	var out []string
	for _, i := range missing {
		out = append(out, fmt.Sprintf("%s 缺少: %s: %s", label, want[i].Name, want[i].Value))
	}
	for _, i := range extra {
		out = append(out, fmt.Sprintf("%s 多出: %s: %s", label, got[i].Name, got[i].Value))
	}
	out = append(out, diffPairValues(label, want, got, pairs)...)
	if !strict {
		return out
	}
	out = append(out, diffPairNames(label, want, got, pairs)...)
	if line := diffPairOrder(label, want, got, pairs); line != "" {
		out = append(out, line)
	}
	return out
}

// diffPairValues 比较配上对的头的值；同名头出现不止一次时在名字后面标出是第几个。
func diffPairValues(label string, want, got []Header, pairs []headerPair) []string {
	wantCount, gotCount := headerOccurrences(want), headerOccurrences(got)
	seen := make(map[string]int)
	var out []string
	for _, p := range pairs {
		key := strings.ToLower(want[p.w].Name)
		seen[key]++
		if want[p.w].Value == got[p.g].Value {
			continue
		}
		name := want[p.w].Name
		if max(wantCount[key], gotCount[key]) > 1 {
			name = fmt.Sprintf("%s（第 %d 个）", name, seen[key])
		}
		out = append(out, fmt.Sprintf("%s %s: 期望 %q, 实际 %q", label, name, want[p.w].Value, got[p.g].Value))
	}
	return out
}

// diffPairNames 比较配上对的头的名字写法（大小写），只在严格口径下使用。
func diffPairNames(label string, want, got []Header, pairs []headerPair) []string {
	var out []string
	for _, p := range pairs {
		if want[p.w].Name != got[p.g].Name {
			out = append(out, fmt.Sprintf("%s 名称大小写不同: 期望 %q, 实际 %q", label, want[p.w].Name, got[p.g].Name))
		}
	}
	return out
}

// diffPairOrder 只在严格口径下使用，只看配上对的头：它们在两个列表里的相对顺序不同就返回一行说明，否则返回空串。
func diffPairOrder(label string, want, got []Header, pairs []headerPair) string {
	inGotOrder := slices.Clone(pairs)
	slices.SortFunc(inGotOrder, func(a, b headerPair) int { return a.g - b.g })
	if slices.Equal(pairs, inGotOrder) {
		return ""
	}
	wantNames := make([]string, len(pairs))
	gotNames := make([]string, len(pairs))
	for i := range pairs {
		wantNames[i] = want[pairs[i].w].Name
		gotNames[i] = got[inGotOrder[i].g].Name
	}
	return fmt.Sprintf("%s 顺序不同: 期望 [%s], 实际 [%s]", label, strings.Join(wantNames, " "), strings.Join(gotNames, " "))
}
