package main

import (
	"bytes"
	"strings"
	"testing"
)

// TestRun_exitCodes 核对退出码约定：无违规 0、有违规 1、参数或路径错误 2，
// 并核对违规输出里带有「文件:行 规则」。
func TestRun_exitCodes(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		code     int
		wantOut  string
		wantErrs string
	}{
		{"无违规", []string{"../../testdata/good"}, 0, "", ""},
		{"有违规", []string{"../../testdata/bad/missing_comment.go"}, 1, "missing_comment.go:5 missing-comment", "共 3 处问题"},
		{"没有参数", nil, 2, "", "用法"},
		{"路径不存在", []string{"../../testdata/nope"}, 2, "", "lintfuncs:"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			if got := run(c.args, &out, &errOut); got != c.code {
				t.Fatalf("退出码 got %d want %d", got, c.code)
			}
			if !strings.Contains(out.String(), c.wantOut) || !strings.Contains(errOut.String(), c.wantErrs) {
				t.Fatalf("输出不符\nstdout=%q\nstderr=%q", out.String(), errOut.String())
			}
		})
	}
}
