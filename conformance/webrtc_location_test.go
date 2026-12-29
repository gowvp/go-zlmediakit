//go:build zlmrtcfixture

package conformance

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
)

// TestWebRTCLocationFixture 单独启动带固定凭证的子进程，验证服务端实际写入 Location 的转义和删除会话的解析。
// 独立运行 go test -tags zlmrtcfixture -run '^TestWebRTCLocationFixture$' -count=1 ./conformance，不与随机凭证进程混用。
func TestWebRTCLocationFixture(t *testing.T) {
	target, err := harness.TargetFromEnv()
	if err != nil || target != harness.TargetGo || os.Getenv("ZLM_RECORD") == "1" {
		t.Fatal("固定输入只能用于 Go 隔离进程", err)
	}
	fixedRTCInputs(t)
	s := harness.StartServer(t, harness.StartOptions{})
	prefix := s.HTTPBaseURL() + "/index/api/delete_webrtc?"
	status, answer, location := whipRequest(t, s.HTTPBaseURL()+whipURL+"escape", whipOffer(t))
	if status != http.StatusCreated || !strings.Contains(answer, "a=ice-ufrag:Ab+/9\r\n") || location != prefix+"id=Ab%2B%2F9&token=token%2B%2F9" {
		t.Fatal("服务未按上游样本转义两项凭证", status)
	}
	for i, req := range []string{location + "X", location, location} {
		code, _, next := whipRequest(t, req, "")
		if next != "" || code != []int{http.StatusUnauthorized, http.StatusOK, http.StatusNotFound}[i] {
			t.Fatalf("第 %d 次注销状态异常 %d", i+1, code)
		}
		t.Logf("第 %d 次注销 HTTP %d", i+1, code)
	}
}

// fixedRTCInputs 生产代码用 rand.Text，不会生成 + 或 /。仅替换两处随机输入，保留整个 HTTP、协商、鉴权和会话回收路径。
func fixedRTCInputs(t *testing.T) {
	t.Helper()
	file := filepath.Join(harness.ModuleRoot(t), "internal", "webrtc", "manager.go")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	src := string(data)
	for old, value := range map[string]string{
		"cfg.IceUfrag = rand.Text()[:12]": `cfg.IceUfrag = "Ab+/9"`,
		"p.token = rand.Text()":           `p.token = "token+/9"`,
	} {
		if strings.Count(src, old) != 1 {
			t.Fatal("无法唯一定位随机输入", old)
		}
		src = strings.Replace(src, old, value, 1)
	}
	dir := t.TempDir()
	input, overlay := filepath.Join(dir, "manager.go"), filepath.Join(dir, "overlay.json")
	if err = os.WriteFile(input, []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	spec, err := json.Marshal(map[string]any{"Replace": map[string]string{file: input}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(overlay, spec, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOFLAGS", os.Getenv("GOFLAGS")+" -overlay="+overlay)
}
