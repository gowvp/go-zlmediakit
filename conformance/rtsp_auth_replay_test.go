package conformance

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	"github.com/gowvp/go-zlmediakit/internal/config"
	"github.com/gowvp/go-zlmediakit/internal/hook"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtsp"
)

// replayAuthCases 每个用例独占配置和本地 HTTP 接收器，允许多个鉴权客户端并发回放。
func replayAuthCases(t *testing.T) {
	for _, group := range []struct {
		basic bool
		cases []authCase
	}{
		{false, digestCases()}, {true, basicCases()},
	} {
		for _, c := range group.cases {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				raw, err := os.ReadFile(harness.GoldenPath(t, "rtsp/auth", c.name))
				if err != nil {
					t.Fatal(err)
				}
				var want authTrace
				if err := json.Unmarshal(raw, &want); err != nil {
					t.Fatal(err)
				}
				c.replay(t, group.basic, want)
			})
		}
	}
}

// authClient 配置仓库的真实客户端，请求路径和应答与官方版的本地接收器一致。
func authClient(t *testing.T, h *harness.HookServer) *hook.Client {
	cfg := config.New()
	values := map[string]string{
		config.KeyMediaServerID: harness.ConformanceMediaServerID,
		"hook.enable":           "1", "hook.retry": "0", "hook.timeoutSec": authTimeout,
	}
	for _, name := range []string{"on_rtsp_realm", "on_rtsp_auth", "on_play"} {
		values["hook."+name] = h.BaseURL() + "/" + name
	}
	if _, err := cfg.Update(values, nil, filepath.Join(t.TempDir(), "config.ini")); err != nil {
		t.Fatal(err)
	}
	return hook.New(cfg, nil)
}

// replay 把官方交换分解为组件可观察的挑战值、鉴权判断和真实 HTTP 请求。
// 此处由测试驱动 Hook 调用，实际调度、RTSP 状态行和连接关闭由会话黑盒验证。
func (c authCase) replay(t *testing.T, basic bool, want authTrace) {
	h := harness.StartHookServer(t)
	c.setReplies(h, true)
	client := authClient(t, h)
	info := media.MediaInfo{Vhost: media.DefaultVhost, App: "live", Stream: "chk30", Schema: "rtsp"}
	session := hook.Session{IP: "127.0.0.1", Port: 12345, ID: "1-1"}
	realm := client.RtspRealm(t.Context(), info, session)
	nonce := rtsp.MakeNonce()
	passed := false
	if realm == "" {
		if err := client.Play(t.Context(), info, session); err != nil {
			t.Fatal(err)
		}
		passed = true
	} else {
		for _, r := range want.Responses {
			if r.Status == 401 && r.Challenge != strings.Replace(rtsp.MakeChallenge(realm, basic, nonce), nonce, "<nonce>", 1) {
				t.Errorf("挑战与官方 %q 不符，实际域为 %q", r.Challenge, realm)
			}
		}
		credentials := c.authorization(nonce, "rtsp://127.0.0.1:554"+authPath)
		passed = c.verifyAuth(t, client, info, session, authInput{realm, nonce, credentials})
	}
	status := want.Responses[len(want.Responses)-1].Status
	if passed != (status == 404) {
		t.Errorf("官方最终响应 %d，Go 组件放行=%t", status, passed)
	}
	if got := authCalls(t, h.Records()); !reflect.DeepEqual(got, want.Hooks) {
		t.Errorf("Hook 实际为 %+v，官方为 %+v", got, want.Hooks)
	}
}

type authInput struct {
	realm, nonce, header string
}

// verifyAuth 根据解析结果选取要请求的密码。无法进入取密步骤时仍独立测试校验器，
// 防止测试里的分支替产品拦掉错误请求。密码来自本地账号或真实 HTTP 回复。
func (c authCase) verifyAuth(t *testing.T, client *hook.Client, info media.MediaInfo, s hook.Session, in authInput) bool {
	kind, params, user, pass, err := rtsp.ParseAuthorization(in.header)
	if err != nil {
		return false
	}
	basic := kind == "Basic"
	if !basic {
		user = params["username"]
		if params["realm"] != in.realm || params["nonce"] != in.nonce || user == "" || params["uri"] == "" || params["response"] == "" {
			return rtsp.VerifyDigest(params, in.realm, in.nonce, "pw", false) == nil
		}
	}
	result, err := client.RtspAuth(t.Context(), info, s, in.realm, user, basic)
	failed := in.realm == hook.UnAuthedRealm || c.authDelay > 0 || c.name == "authDeny" || c.name == "authInvalid"
	if (err != nil) != failed {
		t.Fatalf("取密码期望失败=%t，实际错误为 %v", failed, err)
	}
	if c.authDelay > 0 && !strings.Contains(err.Error(), "wait http response complete timeout") {
		t.Fatalf("取密码应该超时，实际为 %v", err)
	}
	if err != nil && (result.Encrypted || !regexp.MustCompile(`^[a-zA-Z0-9]{12}$`).MatchString(result.Passwd)) {
		t.Fatalf("取密失败后没有生成 12 位字母数字错密码：%v", err)
	}
	if basic {
		return rtsp.VerifyBasic(pass, result.Passwd)
	}
	return rtsp.VerifyDigest(params, in.realm, in.nonce, result.Passwd, result.Encrypted) == nil
}
