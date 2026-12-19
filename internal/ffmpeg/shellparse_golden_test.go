package ffmpeg

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// shellparseCase 是探针金样里的一条命令行语料：输入和官方 ShellParser 的输出都用十六进制保存，免得转义字符在 JSON 里走样。
type shellparseCase struct {
	Name  string `json:"name"`
	Input struct {
		TextHex string `json:"text_hex"`
	} `json:"input"`
	Expect struct {
		OK          bool     `json:"ok"`
		ErrorPos    int      `json:"error_pos"`
		ErrorMsgHex string   `json:"error_msg_hex"`
		ArgsHex     []string `json:"args_hex"`
	} `json:"expect"`
}

// shellparseGolden 是探针金样 JSON 的顶层结构。
type shellparseGolden struct {
	Cases []shellparseCase `json:"cases"`
}

// TestParseShellLike_golden 与上游 ShellParser 探针金样逐条对照，覆盖转义与报错路径。
func TestParseShellLike_golden(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "..", "testdata", "golden", "probes", "process_shellparse.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var g shellparseGolden
	if err := json.Unmarshal(data, &g); err != nil {
		t.Fatal(err)
	}
	for _, tc := range g.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			checkShellCase(t, tc)
		})
	}
}

// checkShellCase 用 ParseShellLike 切分一条语料，再和官方的结果比：成功时比参数，失败时比报错位置和报错文字。
func checkShellCase(t *testing.T, tc shellparseCase) {
	t.Helper()
	got := ParseShellLike(string(decodeHex(t, tc.Input.TextHex)))
	if got.OK != tc.Expect.OK {
		t.Fatalf("ok=%v 期望 %v msg=%q", got.OK, tc.Expect.OK, got.ErrorMsg)
	}
	if !tc.Expect.OK {
		wantMsg := string(decodeHex(t, tc.Expect.ErrorMsgHex))
		if got.ErrorPos != tc.Expect.ErrorPos || got.ErrorMsg != wantMsg {
			t.Fatalf("报错位置 %d 文字 %q，期望位置 %d 文字 %q", got.ErrorPos, got.ErrorMsg, tc.Expect.ErrorPos, wantMsg)
		}
		return
	}
	if len(got.Args) != len(tc.Expect.ArgsHex) {
		t.Fatalf("args=%v 期望 %d 个", got.Args, len(tc.Expect.ArgsHex))
	}
	for i, hx := range tc.Expect.ArgsHex {
		if want := decodeHex(t, hx); got.Args[i] != string(want) {
			t.Fatalf("arg[%d]=%x 期望 %x", i, []byte(got.Args[i]), want)
		}
	}
}

// decodeHex 把金样里的十六进制语料还原成字节；空串表示空切片。
func decodeHex(t *testing.T, hx string) []byte {
	t.Helper()
	if hx == "" {
		return nil
	}
	b, err := hex.DecodeString(hx)
	if err != nil {
		t.Fatalf("金样里的十六进制不合法 %q: %v", hx, err)
	}
	return b
}
