package rtsp

import (
	"encoding/base64"
	"strings"
	"testing"
)

// TestMakeChallenge 验证 WWW-Authenticate 头格式。
func TestMakeChallenge(t *testing.T) {
	d := MakeChallenge("live", false, "123456")
	if d != `Digest realm="live",nonce="123456"` {
		t.Fatalf("Digest 挑战不对: %s", d)
	}
	b := MakeChallenge("live", true, "123456")
	if b != `Basic realm="live"` {
		t.Fatalf("Basic 挑战不对: %s", b)
	}
}

// TestMakeNonce 验证随机 Nonce 生成长度。
func TestMakeNonce(t *testing.T) {
	n1 := MakeNonce()
	n2 := MakeNonce()
	if len(n1) != 32 || len(n2) != 32 {
		t.Fatalf("nonce 长度应为 32: %s, %s", n1, n2)
	}
	if n1 == n2 {
		t.Fatal("两次生成的 nonce 不应相同")
	}
}

// TestParseAuthorization 验证凭据头基本解析。
func TestParseAuthorization(t *testing.T) {
	if _, _, _, _, err := ParseAuthorization(""); err == nil {
		t.Fatal("空头应报错")
	}
	if _, _, _, _, err := ParseAuthorization("invalid"); err == nil {
		t.Fatal("缺少空格应报错")
	}

	rawBasic := base64.StdEncoding.EncodeToString([]byte("admin:pass123"))
	typ, _, u, p, err := ParseAuthorization("Basic " + rawBasic)
	if err != nil || typ != "Basic" || u != "admin" || p != "pass123" {
		t.Fatalf("Basic 解析失败: %s, %s, %s, %v", typ, u, p, err)
	}

	if _, _, _, _, err := ParseAuthorization("Basic !!!"); err == nil {
		t.Fatal("非法 base64 应报错")
	}
	noColon := base64.StdEncoding.EncodeToString([]byte("adminpass"))
	if _, _, _, _, err := ParseAuthorization("Basic " + noColon); err == nil {
		t.Fatal("缺少冒号应报错")
	}

	digestHdr := `Digest username="user1", realm="myrealm", nonce="abc123nonce", uri="rtsp://localhost/live/test", response="deadbeef"`
	typ, params, _, _, err := ParseAuthorization(digestHdr)
	if err != nil || typ != "Digest" {
		t.Fatalf("Digest 解析失败: %v", err)
	}
	if params["username"] != "user1" || params["realm"] != "myrealm" || params["nonce"] != "abc123nonce" || params["response"] != "deadbeef" {
		t.Fatalf("Digest 参数不对: %+v", params)
	}
}

// TestVerifyDigest 验证 Digest 校验逻辑。
// 允许超长：表驱动覆盖 Digest 鉴权完整正常路径与错误路径校验。
func TestVerifyDigest(t *testing.T) {
	user := "alice"
	realm := "testrealm"
	pwd := "secret"
	nonce := "noncestr"
	uri := "rtsp://127.0.0.1/live/st"

	// 用独立工具按 DESCRIBE 计算固定向量，避免生成器和校验器同时算错。
	const resp = "8166e2fff69ffc033c4a36652a30176e"
	params := map[string]string{
		"username": user,
		"realm":    realm,
		"nonce":    nonce,
		"uri":      uri,
		"response": resp,
	}

	if err := VerifyDigest(params, realm, nonce, pwd, false); err != nil {
		t.Fatalf("明文密码校验失败: %v", err)
	}

	const ha1 = "5fb64a97dd09cf7960293cbd09f57def"
	if err := VerifyDigest(params, realm, nonce, ha1, true); err != nil {
		t.Fatalf("密文密码校验失败: %v", err)
	}

	paramsBad := map[string]string{
		"username": user,
		"realm":    realm,
		"nonce":    nonce,
		"uri":      uri,
		"response": "wrong",
	}
	if err := VerifyDigest(paramsBad, realm, nonce, pwd, false); err == nil {
		t.Fatal("密码错误应校验失败")
	}

	if err := VerifyDigest(params, "otherRealm", nonce, pwd, false); err == nil {
		t.Fatal("realm 不符应校验失败")
	}

	if err := VerifyDigest(params, realm, "otherNonce", pwd, false); err == nil {
		t.Fatal("nonce 不符应校验失败")
	}

	paramsEmpty := map[string]string{"realm": realm, "nonce": nonce}
	if err := VerifyDigest(paramsEmpty, realm, nonce, pwd, false); err == nil {
		t.Fatal("缺少必填参数应校验失败")
	}
}

// TestVerifyBasic 验证 Basic 密码比对。
func TestVerifyBasic(t *testing.T) {
	if !VerifyBasic("pwd", "pwd") {
		t.Fatal("相同密码应通过")
	}
	if VerifyBasic("pwd", "other") {
		t.Fatal("不同密码应失败")
	}
}

// TestOracleQuirksMatrix 核对历史样本，防止空白和重复参数修正改变原有结果。
// 允许超长：按官方对照顺序集中保留基础用例及 E、F 两组边界。
func TestOracleQuirksMatrix(t *testing.T) {
	realm := "testrealm"
	nonce := "1234567890abcdef"
	uri := "rtsp://127.0.0.1/live/chk30"
	goodPwd := "pw"

	// 1. Digest 标准写法：通过
	const stdResp = "47c3f129f0ad7fd8e8fb759e786e93a1"
	hdr1 := `Digest username="user", realm="` + realm + `", nonce="` + nonce + `", uri="` + uri + `", response="` + stdResp + `"`
	typ, p, _, _, err := ParseAuthorization(hdr1)
	if err != nil || typ != "Digest" || VerifyDigest(p, realm, nonce, goodPwd, false) != nil {
		t.Fatalf("1. Digest 标准写法期望通过，实际 err=%v", err)
	}

	// 2. Digest 字段名首字母大写（Username、Realm、Nonce、Uri、Response）：通过
	hdr2 := `Digest Username="user", Realm="` + realm + `", Nonce="` + nonce + `", Uri="` + uri + `", Response="` + stdResp + `"`
	typ, p, _, _, err = ParseAuthorization(hdr2)
	if err != nil || typ != "Digest" || VerifyDigest(p, realm, nonce, goodPwd, false) != nil {
		t.Fatalf("2. Digest 字段名首字母大写期望通过，实际 err=%v", err)
	}

	// 3. 方案名小写 digest ...：401 并断开（返回 ErrBadAuthHeader）
	hdr3 := `digest username="user", realm="` + realm + `", nonce="` + nonce + `", uri="` + uri + `", response="` + stdResp + `"`
	if _, _, _, _, err = ParseAuthorization(hdr3); err == nil {
		t.Fatal("3. 小写方案名 digest 期望被拒绝")
	}

	// 4. 响应值大写、值不带引号、Digest 后两个空格：通过
	upperResp := strings.ToUpper(stdResp)
	hdr4 := `Digest  username=user, realm=` + realm + `, nonce=` + nonce + `, uri=` + uri + `, response=` + upperResp
	typ, p, _, _, err = ParseAuthorization(hdr4)
	if err != nil || typ != "Digest" || VerifyDigest(p, realm, nonce, goodPwd, false) != nil {
		t.Fatalf("4. 响应值大写无引号多空格期望通过，实际 err=%v", err)
	}

	// 5. 响应错、nonce 错：拒绝
	hdr5BadResp := `Digest username="user", realm="` + realm + `", nonce="` + nonce + `", uri="` + uri + `", response="badresp"`
	_, p5, _, _, err5 := ParseAuthorization(hdr5BadResp)
	if err5 != nil || VerifyDigest(p5, realm, nonce, goodPwd, false) == nil {
		t.Fatal("5. 响应错误期望拒绝")
	}
	hdr5BadNonce := `Digest username="user", realm="` + realm + `", nonce="badnonce", uri="` + uri + `", response="` + stdResp + `"`
	_, p5n, _, _, err5n := ParseAuthorization(hdr5BadNonce)
	if err5n != nil || VerifyDigest(p5n, realm, nonce, goodPwd, false) == nil {
		t.Fatal("5. nonce 错误期望拒绝")
	}

	// 6. Basic user:pw：通过
	raw6 := base64.StdEncoding.EncodeToString([]byte("user:pw"))
	typ, _, u, pass, err := ParseAuthorization("Basic " + raw6)
	if err != nil || typ != "Basic" || u != "user" || pass != goodPwd {
		t.Fatalf("6. Basic user:pw 期望通过: %v", err)
	}

	// 7. Basic user:pw:extra，passwd=pw：通过（只取第二段）
	raw7 := base64.StdEncoding.EncodeToString([]byte("user:pw:extra"))
	typ, _, u, pass, err = ParseAuthorization("Basic " + raw7)
	if err != nil || typ != "Basic" || u != "user" || pass != goodPwd {
		t.Fatalf("7. Basic user:pw:extra 期望通过并取第二段，得到 %q", pass)
	}

	// 8. Basic user:a:b，passwd=a:b：401（第二段是 a，不等于 a:b，因此密码不匹配）
	raw8 := base64.StdEncoding.EncodeToString([]byte("user:a:b"))
	_, _, _, pass8, err := ParseAuthorization("Basic " + raw8)
	if err != nil || VerifyBasic(pass8, "a:b") {
		t.Fatal("8. Basic user:a:b 当目标密码为 a:b 时期望校验失败")
	}

	// 9. Basic user:（空密码），passwd 为空：401（有效段不足两段）
	raw9 := base64.StdEncoding.EncodeToString([]byte("user:"))
	if _, _, _, _, err = ParseAuthorization("Basic " + raw9); err == nil {
		t.Fatal("9. Basic user: 空密码期望返回格式错误")
	}

	// 10. Basic :pw（空用户名）：401（有效段不足两段）
	raw10 := base64.StdEncoding.EncodeToString([]byte(":pw"))
	if _, _, _, _, err = ParseAuthorization("Basic " + raw10); err == nil {
		t.Fatal("10. Basic :pw 空用户名期望返回格式错误")
	}

	// 11. Basic user::pw：通过（空段被丢弃）
	raw11 := base64.StdEncoding.EncodeToString([]byte("user::pw"))
	typ, _, u, pass, err = ParseAuthorization("Basic " + raw11)
	if err != nil || typ != "Basic" || u != "user" || pass != goodPwd {
		t.Fatalf("11. Basic user::pw 期望丢弃空段后通过: u=%q, pass=%q, err=%v", u, pass, err)
	}

	// 12. Basic base64 缺 = 填充：通过
	raw12 := strings.TrimRight(base64.StdEncoding.EncodeToString([]byte("user:pw")), "=")
	typ, _, u, pass, err = ParseAuthorization("Basic " + raw12)
	if err != nil || typ != "Basic" || u != "user" || pass != goodPwd {
		t.Fatalf("12. Basic 缺填充期望通过: %v", err)
	}

	// 13. 方案名小写 basic ...：401 拒绝（返回 ErrBadAuthHeader）
	if _, _, _, _, err = ParseAuthorization("basic " + raw6); err == nil {
		t.Fatal("13. 小写方案名 basic 期望被拒绝")
	}

	// 14. Basic 密码错：拒绝
	if VerifyBasic("wrongpass", goodPwd) {
		t.Fatal("14. Basic 密码错期望被拒绝")
	}

	// E1. Basic dXNlcjpwdw==garbage（= 后有多余内容）：通过
	typ, _, u, pass, err = ParseAuthorization("Basic dXNlcjpwdw==garbage")
	if err != nil || typ != "Basic" || u != "user" || pass != goodPwd {
		t.Fatalf("E1. = 后有多余内容期望通过: u=%q, pass=%q, err=%v", u, pass, err)
	}

	// E2. Basic  dXNlcjpwdw==（Basic 后两个空格）：401 拒绝（返回 ErrBadAuthHeader）
	if _, _, _, _, err = ParseAuthorization("Basic  dXNlcjpwdw=="); err == nil {
		t.Fatal("E2. Basic 后多个空格期望被拒绝")
	}

	// E4. Basic YTpiZ（a:b 的 base64 YTpi 后多一个字符 Z，对 4 余 1），passwd=b：通过
	typ, _, u, pass, err = ParseAuthorization("Basic YTpiZ")
	if err != nil || typ != "Basic" || u != "a" || pass != "b" {
		t.Fatalf("E4. 对 4 余 1 字符忽略期望通过: u=%q, pass=%q, err=%v", u, pass, err)
	}

	// F1. Digest username=" admin "（引号内侧两端有空格）：通过
	hdrF1 := `Digest username=" user ", realm="` + realm + `", nonce="` + nonce + `", uri="` + uri + `", response="` + stdResp + `"`
	typ, p, _, _, err = ParseAuthorization(hdrF1)
	if err != nil || typ != "Digest" || VerifyDigest(p, realm, nonce, goodPwd, false) != nil {
		t.Fatalf("F1. username 引号内空格期望通过，实际 err=%v", err)
	}

	// F2. Digest response=" <正确值> "：通过
	hdrF2 := `Digest username="user", realm="` + realm + `", nonce="` + nonce + `", uri="` + uri + `", response=" ` + stdResp + ` "`
	typ, p, _, _, err = ParseAuthorization(hdrF2)
	if err != nil || typ != "Digest" || VerifyDigest(p, realm, nonce, goodPwd, false) != nil {
		t.Fatalf("F2. response 引号内空格期望通过，实际 err=%v", err)
	}

	// F3. Digest 键带引号 "username"="admin"：通过
	hdrF3 := `Digest "username"="user", "realm"="` + realm + `", "nonce"="` + nonce + `", "uri"="` + uri + `", "response"="` + stdResp + `"`
	typ, p, _, _, err = ParseAuthorization(hdrF3)
	if err != nil || typ != "Digest" || VerifyDigest(p, realm, nonce, goodPwd, false) != nil {
		t.Fatalf("F3. Digest 键带引号期望通过，实际 err=%v", err)
	}
}
