package apidiff

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// draftSamples 是生成草表时常见参数名的样例取值；其余参数的样例留空，必须人工补写。
var draftSamples = map[string]string{
	"schema":    "rtmp",
	"vhost":     "__defaultVhost__",
	"app":       "live",
	"stream":    "apidiff",
	"stream_id": "apidiff",
	"key":       "apidiff-key",
}

// DraftSpec 把抽取结果整理成规格表草稿：只收 baseline（官方版 getApiList 的路径）里有的接口，
// baseline 为空时全收。草稿里没有样例的参数 Sample 是空串，需要人工补全后才能通过 Validate。
// 第二个返回值是给人看的说明：源码里有但官方版没有的路径（按条件编译被排除），以及官方版有但源码里抽不到的路径。
func DraftSpec(ex []Extracted, baseline []string) (Spec, []string) {
	spec := Spec{Version: SpecVersion, Source: "上游 ZLMediaKit server/WebApi.cpp 抽取的草稿，需人工校正"}
	var notes []string
	want := map[string]bool{}
	for _, p := range baseline {
		want[p] = true
	}
	for _, e := range ex {
		if len(baseline) > 0 && !want[e.Path] {
			notes = append(notes, fmt.Sprintf("源码里有 %s（条件 %q），官方版 getApiList 里没有，已排除", e.Path, e.Guard))
			continue
		}
		delete(want, e.Path)
		spec.APIs = append(spec.APIs, draftAPI(e))
	}
	for _, p := range slices.Sorted(maps.Keys(want)) {
		notes = append(notes, fmt.Sprintf("官方版 getApiList 里有 %s，源码里没有抽到", p))
	}
	slices.SortFunc(spec.APIs, func(a, b API) int { return strings.Compare(a.Name, b.Name) })
	return spec, notes
}

// draftAPI 把一个抽取结果变成规格草稿：必填参数取第一个 CHECK_ARGS 的名字。
func draftAPI(e Extracted) API {
	a := API{Name: e.Name, Path: e.Path, Style: e.Style, Secret: e.Secret}
	var required []string
	if len(e.Checks) > 0 {
		a.RequiredText = e.Checks[0].Text
		required = e.Checks[0].Names
	}
	for _, h := range e.Params {
		a.Params = append(a.Params, Param{
			Name:     h.Name,
			Kind:     h.Kind,
			Required: slices.Contains(required, h.Name),
			Sample:   draftSamples[h.Name],
		})
	}
	return a
}

// BaselinePaths 从官方版 getApiList 的金样（对照测试台金样 v2 格式）里取出 74 个接口路径。
// 只认第一条 http 观测，响应体必须是 {"code":0,"data":[路径...]}。
func BaselinePaths(golden []byte) ([]string, error) {
	var g struct {
		Observations []struct {
			Kind     string `json:"kind"`
			Response struct {
				BodyText string `json:"body_text"`
			} `json:"response"`
		} `json:"observations"`
	}
	if err := json.Unmarshal(golden, &g); err != nil {
		return nil, fmt.Errorf("解析金样: %w", err)
	}
	if len(g.Observations) == 0 || g.Observations[0].Kind != "http" {
		return nil, errors.New("金样里没有 http 观测")
	}
	var body struct {
		Code int      `json:"code"`
		Data []string `json:"data"`
	}
	if err := json.Unmarshal([]byte(g.Observations[0].Response.BodyText), &body); err != nil {
		return nil, fmt.Errorf("解析金样里的响应体: %w", err)
	}
	if body.Code != 0 || len(body.Data) == 0 {
		return nil, errors.New("金样里的 getApiList 响应不是成功的非空列表")
	}
	return body.Data, nil
}

// CheckResult 是规格表对照源码与官方版的结果：Errors 必须修，Notes 只是提醒。
type CheckResult struct {
	Errors []string
	Notes  []string
}

// CheckSpec 把已入库的规格表对照官方版接口列表和上游源码：
//   - 规格表的接口集合必须正好是官方版 getApiList 的路径；
//   - 源码里 CHECK_ARGS 的必填名必须都登记为必填，原文与规格表的 required_text 一致；
//   - 源码里直接调用 CHECK_SECRET 的接口，规格表必须标 secret；
//   - 源码读取了规格表没有登记的参数，只给提醒（有些参数经过辅助函数读取，抽取不到，也有些是内部用的）。
func CheckSpec(spec Spec, ex []Extracted, baseline []string) CheckResult {
	var r CheckResult
	r.Errors = append(r.Errors, compareSets(spec, baseline)...)
	for _, e := range ex {
		a, ok := spec.Find(e.Name)
		if !ok || a.Path != e.Path {
			continue
		}
		e1, n1 := checkOne(a, e)
		r.Errors = append(r.Errors, e1...)
		r.Notes = append(r.Notes, n1...)
	}
	return r
}

// compareSets 比较规格表与官方版接口列表，两个方向的缺口都报出来。
func compareSets(spec Spec, baseline []string) []string {
	var errs []string
	have := map[string]bool{}
	for _, a := range spec.APIs {
		have[a.Path] = true
	}
	for _, p := range baseline {
		if !have[p] {
			errs = append(errs, fmt.Sprintf("官方版有 %s，规格表里没有", p))
		}
	}
	for _, a := range spec.APIs {
		if !slices.Contains(baseline, a.Path) {
			errs = append(errs, fmt.Sprintf("规格表有 %s，官方版 getApiList 里没有", a.Path))
		}
	}
	return errs
}

// checkOne 对照一个接口的规格与源码抽取结果。
func checkOne(a API, e Extracted) (errs, notes []string) {
	if e.Secret && !a.Secret {
		errs = append(errs, fmt.Sprintf("%s: 源码里调用了 CHECK_SECRET，规格表却没有标 secret", a.Name))
	}
	if len(e.Checks) > 0 {
		for _, n := range e.Checks[0].Names {
			if !isRequired(a, n) {
				errs = append(errs, fmt.Sprintf("%s: 源码 CHECK_ARGS 要求 %s，规格表没有登记为必填", a.Name, n))
			}
		}
		if a.RequiredText != e.Checks[0].Text {
			errs = append(errs, fmt.Sprintf("%s: required_text 是 %q，源码 CHECK_ARGS 原文是 %q", a.Name, a.RequiredText, e.Checks[0].Text))
		}
	}
	for _, h := range e.Params {
		if !a.hasParam(h.Name) {
			notes = append(notes, fmt.Sprintf("%s: 源码读取了参数 %s，规格表没有登记", a.Name, h.Name))
		}
	}
	return errs, notes
}

// isRequired 判断规格表里某个参数是不是必填。
func isRequired(a API, name string) bool {
	return slices.ContainsFunc(a.Params, func(p Param) bool { return p.Name == name && p.Required })
}
