package apidiff

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	// committedSpecPath、committedOwnersPath 是仓库里提交的规格表和负责卡登记；committedGoldenPath 是官方版 getApiList 的金样。
	committedSpecPath   = "../../testdata/apidiff/params.json"
	committedOwnersPath = "../../testdata/apidiff/owners.json"
	committedGoldenPath = "../../testdata/golden/conformance/TestEnv_getApiList.json"

	// officialAPICount 是官方镜像 getApiList 返回的接口数（含根路径 /index/）。
	officialAPICount = 74

	// minCasesPerAPI 是验收要求：每个接口至少有这么多条用例。
	minCasesPerAPI = 6
)

// loadCommittedSpec 读取仓库里提交的规格表，读不进来就终止测试。
func loadCommittedSpec(t *testing.T) Spec {
	t.Helper()
	spec, err := LoadSpec(committedSpecPath)
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

// loadCommitted 读取仓库里提交的规格表和负责卡登记，读不进来就终止测试。
func loadCommitted(t *testing.T) (Spec, Owners) {
	t.Helper()
	spec := loadCommittedSpec(t)
	owners, err := LoadOwners(committedOwnersPath, spec)
	if err != nil {
		t.Fatal(err)
	}
	return spec, owners
}

// TestCommitted_canonicalFormat 验证提交的两份数据文件是 apidiff fmt 的固定格式：
// 重新序列化后和文件内容逐字节相同，这样审查差异时不会混进格式噪音。
func TestCommitted_canonicalFormat(t *testing.T) {
	spec, owners := loadCommitted(t)
	gotSpec, err := MarshalSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	gotOwners, err := MarshalOwners(owners)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string][]byte{committedSpecPath: gotSpec, committedOwnersPath: gotOwners} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(raw, want) {
			t.Errorf("%s 不是固定格式，运行 apidiff fmt 规整", path)
		}
	}
}

// TestCommitted_matchesOfficialAPIList 验证规格表的接口集合和官方版 getApiList 金样逐个相同：
// 数量是 74，路径一个不多一个不少。
func TestCommitted_matchesOfficialAPIList(t *testing.T) {
	spec := loadCommittedSpec(t)
	golden, err := os.ReadFile(committedGoldenPath)
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := BaselinePaths(golden)
	if err != nil {
		t.Fatal(err)
	}
	if len(baseline) != officialAPICount || len(spec.APIs) != officialAPICount {
		t.Fatalf("官方 %d 个，规格表 %d 个，期望都是 %d", len(baseline), len(spec.APIs), officialAPICount)
	}
	got := map[string]bool{}
	for _, a := range spec.APIs {
		got[a.Path] = true
	}
	for _, p := range baseline {
		if !got[p] {
			t.Errorf("官方版有而规格表没有: %s", p)
		}
		delete(got, p)
	}
	for p := range got {
		t.Errorf("规格表有而官方版没有: %s", p)
	}
}

// TestCommitted_matchesUpstreamSource 验证规格表和上游 WebApi.cpp 抽出的接口、参数、secret 检查一致（有上游副本时才跑）。
func TestCommitted_matchesUpstreamSource(t *testing.T) {
	ref := os.Getenv("ZLM_REF_DIR")
	if ref == "" {
		ref = filepath.Join("..", "..", "..", "go-zlmediakit-ref")
	}
	raw, err := os.ReadFile(filepath.Join(ref, "ZLMediaKit", "server", "WebApi.cpp"))
	if err != nil {
		t.Skipf("没有上游参考副本（ZLM_REF_DIR=%q）: %v", ref, err)
	}
	ex, err := ExtractAPIs(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	spec := loadCommittedSpec(t)
	golden, err := os.ReadFile(committedGoldenPath)
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := BaselinePaths(golden)
	if err != nil {
		t.Fatal(err)
	}
	res := CheckSpec(spec, ex, baseline)
	if len(res.Errors) > 0 {
		t.Errorf("规格表和上游源码不一致:\n%s", strings.Join(res.Errors, "\n"))
	}
}

// TestCommitted_everyAPIHasEnoughCases 验证验收要求：每个接口至少 6 条用例，用例名在接口内唯一，请求都带着方法和目标。
func TestCommitted_everyAPIHasEnoughCases(t *testing.T) {
	spec := loadCommittedSpec(t)
	total := 0
	for _, api := range spec.APIs {
		cases, err := api.Cases()
		if err != nil {
			t.Fatalf("%s: %v", api.Name, err)
		}
		if len(cases) < minCasesPerAPI {
			t.Errorf("%s 只有 %d 条用例，少于 %d 条", api.Name, len(cases), minCasesPerAPI)
		}
		for _, c := range cases {
			if c.Method == "" || !strings.HasPrefix(strings.ToLower(c.Target), "/index/") {
				t.Errorf("%s %s 的请求不完整: %+v", api.Name, c.Name, c)
			}
		}
		total += len(cases)
	}
	if total < officialAPICount*minCasesPerAPI {
		t.Errorf("用例总数 %d 少于 %d", total, officialAPICount*minCasesPerAPI)
	}
}

// TestCommitted_ownersStates 验证负责卡登记的整体形状：两个 ONVIF 接口永不做（AGENTS.md 规定），其余接口都不是永不做，并且有负责卡。
// 待实现还是已实现随各张卡的进度变化，这里不检查。
func TestCommitted_ownersStates(t *testing.T) {
	spec, owners := loadCommitted(t)
	never := map[string]bool{"searchOnvifDevice": true, "getStreamUrl": true}
	for _, api := range spec.APIs {
		o, ok := owners.Lookup(api.Name)
		if !ok {
			t.Errorf("%s 没有登记负责卡", api.Name)
			continue
		}
		switch {
		case never[api.Name] && o.State() != StateNever:
			t.Errorf("%s 是 ONVIF 接口，应登记为永不实现，实际 %s", api.Name, o.State())
		case !never[api.Name] && o.State() == StateNever:
			t.Errorf("%s 不该登记为永不实现: %s", api.Name, o.Never)
		case !never[api.Name] && o.Card == "":
			t.Errorf("%s 没有负责卡", api.Name)
		}
	}
}
