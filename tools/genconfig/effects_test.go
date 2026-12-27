package main

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// TestConfigEffects 对照官方默认键逐行检查责任卡和复验状态，防止漏键、重键或拿空引用标成已核。
// 两张表各扫描一次，共 184 个键。测试名和配置关联由 TestConfigKeyEvidence 单独检查。
func TestConfigEffects(t *testing.T) {
	raw, err := os.ReadFile(repoFile("docs", "config-effects.md"))
	if err != nil {
		t.Fatal(err)
	}
	keys, err := os.ReadFile(repoFile("docs", "config-keys.md"))
	if err != nil {
		t.Fatal(err)
	}
	rows, refs, entries := docRows(string(raw)), keepColumns(keys), loadEntries(t)
	if len(rows) != len(entries) {
		t.Fatalf("复验条目 %d，官方键 %d", len(rows), len(entries))
	}
	levels := []string{"双端", "专项", "组件", "差异", "待核", "未支持", "排除"}
	for i, row := range rows {
		key := entries[i].Key
		cells := strings.Split(strings.TrimSuffix(strings.TrimPrefix(row, "| "), " |"), " | ")
		if len(cells) != 6 || cells[0] != "`"+key+"`" || cells[1] != refs[key][0] {
			t.Errorf("第 %d 项应为 %s、%s，实际 %s", i+1, key, refs[key][0], row)
			continue
		}
		if !slices.Contains(levels, cells[2]) || !slices.Contains([]string{"空", "配置", "组件", "黑盒"}, cells[3]) {
			t.Errorf("%s 的本轮或原证据层级无效", key)
		}
		if strings.TrimSpace(cells[4]) == "" || strings.TrimSpace(cells[5]) == "" {
			t.Errorf("%s 缺少场景或结论", key)
		}
		if (cells[2] == "双端" || cells[2] == "组件") && refs[key][1] == "" {
			t.Errorf("%s 标为已核，却没有可定位的测试", key)
		}
	}
}
