package conformance

import (
	"crypto/md5"
	"encoding/base64"
	"fmt"
	"strings"
	"time"
)

const (
	// 固定本地测试域和账号，密码及预摘要来自同一组测试数据。
	realmOK    = `{"code":0,"realm":"zlm_realm"}`
	passwordOK = `{"code":0,"encrypted":false,"passwd":"pw"}`
	// Hook 应答延迟超过两端设置的超时和官方定时器的一轮检查间隔。
	authSlow = 8 * time.Second
)

// authCase 只保存输入。是否放行、发哪些 Hook 和断开时机都由官方服务给出。
type authCase struct {
	name, header          string
	realmBody, authBody   string
	realmDelay, authDelay time.Duration
	realmStatus           int
	direct                bool
}

// basicCases 固定历史报文的原始编码和密码，直接带凭据发送，另测先挑战再重试。
func basicCases() []authCase {
	header := "Basic " + base64.StdEncoding.EncodeToString([]byte("user:pw"))
	var cases []authCase
	for _, v := range []struct{ name, header, pwd string }{
		{"B1", header, "pw"}, {"B2", "Basic dXNlcjpwdzpleHRyYQ==", "pw"},
		{"B3", "Basic dXNlcjphOmI=", "a:b"}, {"B4", "Basic dXNlcjo=", ""},
		{"B5", "Basic OnB3", "pw"}, {"B6", strings.TrimRight(header, "="), "pw"},
		{"B7", "basic dXNlcjpwdw==", "pw"}, {"B8", "Basic dXNlcjo6cHc=", "pw"},
		{"B9", "Basic dXNlcjp4eA==", "pw"},
		{"E1", header + "garbage", "pw"}, {"E2", "Basic  dXNlcjpwdw==", "pw"},
		{"E3", "Basic dXNl$cjpwdw==", "pw"}, {"E4", "Basic YTpiZ", "b"},
		{"E5", header + "  ", "pw"}, {"E6", "Basic dXNlcjpwdw-=", "pw"},
		{"E7", "Basic", "pw"}, {"E8", "Basic dXNlcjpw", "p"},
		{"unpadThree", "Basic dXNlcjpwd2Q", "pwd"},
		{"H0", header, "pw"}, {"H1", header + "\v", "pw"}, {"H2", header + "\u00a0", "pw"},
		{"H3", header + "\t", "pw"}, {"H4", header + "\f", "pw"}, {"H5", "\v" + header, "pw"},
	} {
		cases = append(cases, authCase{name: v.name, header: v.header, direct: true,
			authBody: fmt.Sprintf(`{"code":0,"encrypted":false,"passwd":"%s"}`, v.pwd)})
	}
	return append(cases, authCase{name: "basicRetry", header: header})
}

// digestCases 在同一个合法头上只改变指定字段，使每行都能单独定位差异。
// 允许超长：集中列出两轮历史样本和 G 组的原始分隔符，便于逐项复查。
func digestCases() []authCase {
	const user = `username="admin"`
	const fields = user + `, realm="zlm_realm", nonce="$n", uri="$u", response="$r"`
	const standard = "Digest " + fields
	var cases []authCase
	for _, v := range []struct{ name, old, replacement string }{
		{"D1", standard, standard}, {"D2", fields, `Username="admin", Realm="zlm_realm", Nonce="$n", Uri="$u", Response="$r"`},
		{"D3", "Digest", "digest"}, {"D4", "$r", "$R"}, {"D5", `"`, ""}, {"D6", "Digest ", "Digest  "},
		{"D7", "$r", "wrong"}, {"D8", "$n", "badnonce"},
		{"F1", "admin", " admin "}, {"F2", "$r", " $r "}, {"F3", "username", `"username"`},
		{"F4", ", ", ","}, {"F5", "Digest ", "Digest\t"},
		{"G0", standard, standard}, {"G1", "username=", "username=\t"}, {"G2", "username=", "username\t="},
		{"G3", fields, fields + ", uri"}, {"G4a", fields, `username="bad", ` + fields},
		{"G4b", fields, fields + `, username="bad"`},
		{"G5", fields, fields + `, qop="auth", nc=00000001, cnonce="abc", algorithm=MD5`},
		{"G6", `realm="zlm_realm", `, ""}, {"G7", "zlm_realm", "other"},
		{"G8", "$u", "rtsp://example.com/x/y"}, {"G9", "$u", ""}, {"G10", ", ", ",,"},
		{"G11", "$u", "$u?a=b"}, {"G12", fields, `UserName="admin", realm="zlm_realm", NONCE="$n", uri="$u", response="$r"`},
		{"G13", ", ", "\t, "}, {"G14", ", ", ",\t"}, {"G15", fields, fields + "\v"},
		{"G16", fields, fields + ", foo"}, {"G17", fields, fields + ", username"},
		{"G18", fields, "username, " + fields}, {"G19", fields, "\t" + fields},
		{"G20", fields, fields + ","}, {"G21", fields, fields + "\u00a0"}, {"G22", "$r", "$split"},
		{"missingUser", user + ", ", ""}, {"missingNonce", `nonce="$n", `, ""},
		{"missingURI", `uri="$u", `, ""}, {"missingResponse", `, response="$r"`, ""},
		{"quotedFirst", fields, `"username"="bad", ` + fields},
		{"quotedLast", fields, fields + `, "username"="bad"`},
	} {
		cases = append(cases, authCase{name: v.name, header: strings.ReplaceAll(standard, v.old, v.replacement)})
	}
	return append(cases, hookCases(standard)...)
}

// hookCases 分别改变取域和取密码的回复，区分空域、错误回退和进入播放鉴权的路径。
func hookCases(standard string) []authCase {
	return []authCase{
		{name: "ha1", header: standard, authBody: `{"code":0,"encrypted":true,"passwd":"94e46994301e10544e11961a9dac8ca7"}`},
		{name: "basicEncrypted", header: "Basic YWRtaW46cHc=", authBody: `{"code":0,"encrypted":true,"passwd":"pw"}`},
		{name: "emptyRealm", realmBody: `{"code":0,"realm":""}`},
		{name: "missingRealm", realmBody: `{"code":0}`},
		{name: "realmDeny", realmBody: `{"code":-1}`, header: "Basic YWRtaW46cHc="},
		{name: "realmInvalid", realmBody: "oops", header: "Basic YWRtaW46cHc="},
		{name: "realmHTTPError", realmStatus: 500, realmBody: "oops", header: "Basic YWRtaW46cHc="},
		{name: "realmTimeout", realmDelay: authSlow, header: "Basic YWRtaW46cHc="},
		{name: "missingPassword", header: standard, authBody: `{"code":0}`},
		{name: "authDeny", header: standard, authBody: `{"code":-1,"passwd":"pw"}`},
		{name: "authInvalid", header: standard, authBody: "oops"},
		{name: "authTimeout", header: standard, authDelay: authSlow},
	}
}

// authorization 用客户端看到的 nonce 独立计算 DESCRIBE 摘要，避免调用被测生成器自证。
// G8 和 G11 的摘要要用头里的 URI，其余沿用原始请求地址。
func (c authCase) authorization(nonce, uri string) string {
	signed := uri
	switch c.name {
	case "G8":
		signed = "rtsp://example.com/x/y"
	case "G11":
		signed += "?a=b"
	}
	ha2 := md5.Sum([]byte("DESCRIBE:" + signed))
	result := md5.Sum(fmt.Appendf(nil, "94e46994301e10544e11961a9dac8ca7:%s:%x", nonce, ha2))
	resp := fmt.Sprintf("%x", result)
	return strings.NewReplacer("$n", nonce, "$u", uri, "$r", resp, "$R", strings.ToUpper(resp), "$split", resp[:16]+" "+resp[16:]).Replace(c.header)
}
