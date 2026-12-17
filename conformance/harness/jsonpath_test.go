package harness

import (
	"slices"
	"testing"
)

// TestParseJSONPath_segments 覆盖路径语法的每一种合法分段写法。
func TestParseJSONPath_segments(t *testing.T) {
	cases := []struct {
		in   string
		want []pathSeg
	}{
		{"code", []pathSeg{{kind: segKey, key: "code"}}},
		{"data.buildTime", []pathSeg{{kind: segKey, key: "data"}, {kind: segKey, key: "buildTime"}}},
		{`data[0]["http.port"]`, []pathSeg{{kind: segKey, key: "data"}, {kind: segIndex, index: 0}, {kind: segKey, key: "http.port"}}},
		{"items[*].id", []pathSeg{{kind: segKey, key: "items"}, {kind: segStar}, {kind: segKey, key: "id"}}},
	}
	for _, tc := range cases {
		got, err := parseJSONPath(tc.in)
		if err != nil {
			t.Fatalf("%q: %v", tc.in, err)
		}
		if !slices.Equal(got, tc.want) {
			t.Fatalf("%q: 分段 %+v，期望 %+v", tc.in, got, tc.want)
		}
	}
}

// TestParseJSONPath_errors 报告语法错误时带上大致位置。
func TestParseJSONPath_errors(t *testing.T) {
	bad := []string{"", ".key", `data["unclosed`, `data[-1]`, repeat256()}
	for _, p := range bad {
		if _, err := parseJSONPath(p); err == nil {
			t.Fatalf("expected error for %q", p)
		}
	}
}

// repeat256 生成 257 字符的路径用于超长校验。
func repeat256() string {
	const s = "abcdefghij"
	var b []byte
	for len(b) < 257 {
		b = append(b, s...)
	}
	return string(b[:257])
}

// TestLocateJSONValues_scalarPaths 在保留排版的前提下定位标量值的字节区间。
func TestLocateJSONValues_scalarPaths(t *testing.T) {
	raw := []byte("{\n\t\"code\" : 0,\n\t\"data\" : \n\t{\n\t\t\"http.port\" : \"8080\",\n\t\t\"on\" : true,\n\t\t\"n\" : null\n\t}\n}\n")
	spans, err := locateJSONValues(raw, `data["http.port"]`)
	if err != nil || len(spans) != 1 {
		t.Fatalf("locate: %v spans=%d", err, len(spans))
	}
	if got := string(raw[spans[0].start:spans[0].end]); got != `"8080"` {
		t.Fatalf("got %q", got)
	}
}

// TestLocateJSONValues_starZero 当 [*] 匹配不到元素时必须返回空切片而不是错误。
func TestLocateJSONValues_starZero(t *testing.T) {
	raw := []byte(`{"items":[]}`)
	spans, err := locateJSONValues(raw, "items[*].x")
	if err != nil {
		t.Fatal(err)
	}
	if len(spans) != 0 {
		t.Fatalf("want 0 spans got %d", len(spans))
	}
}

// TestScalarText 标量取值：字符串按 JSON 解码，数字、布尔、null 取原文，对象和数组报错。
func TestScalarText(t *testing.T) {
	cases := []struct {
		raw     string
		want    string
		wantErr string
	}{
		{raw: `"abc"`, want: "abc"},
		{raw: `"a\/b"`, want: "a/b"},
		{raw: `"\u00e9\n"`, want: "é\n"},
		{raw: `"\ud83d\ude00"`, want: "😀"},
		{raw: ` 42 `, want: "42"},
		{raw: `-1.5e3`, want: "-1.5e3"},
		{raw: `true`, want: "true"},
		{raw: `null`, want: "null"},
		{raw: `{"a":1}`, wantErr: "指向的是对象或数组，只能作用于字符串、数字、布尔或 null"},
		{raw: `[1]`, wantErr: "指向的是对象或数组，只能作用于字符串、数字、布尔或 null"},
		{raw: ``, wantErr: "值为空"},
	}
	for _, tc := range cases {
		got, err := scalarText([]byte(tc.raw), valueSpan{start: 0, end: len(tc.raw)})
		if tc.wantErr != "" {
			if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("%q: 期望错误 %q 实际 %v", tc.raw, tc.wantErr, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("%q: 期望 %q 实际 %q %v", tc.raw, tc.want, got, err)
		}
	}
}

// TestJSONScalarAtPath 读取 JSON 路径上的字符串或数字标量供后续请求串联。
func TestJSONScalarAtPath(t *testing.T) {
	raw := []byte(`{"data":{"n":42,"s":"ok"}}`)
	s, ok := jsonScalarAtPath(raw, "data.s")
	if !ok || s != "ok" {
		t.Fatalf("s=%q ok=%v", s, ok)
	}
	n, ok := jsonScalarAtPath(raw, "data.n")
	if !ok || n != "42" {
		t.Fatalf("n=%q", n)
	}
}
