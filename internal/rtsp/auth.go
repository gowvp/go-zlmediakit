// Package rtsp 提供 RTSP 协议编解码、分帧与会话鉴权能力。
package rtsp

import (
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
)

// authWhitespace 是官方 Parser 在处理请求头和拆开的参数时去掉的字符，不能扩大到 Unicode 空白。
const authWhitespace = " \r\n\t"

// ErrAuthFailed 表示凭据不匹配或格式不合法导致的鉴权失败。
var ErrAuthFailed = errors.New("rtsp: 鉴权失败")

// ErrBadAuthHeader 表示 Authorization 头部无法解析。
var ErrBadAuthHeader = errors.New("rtsp: Authorization 头部格式错误")

// md5Hex 计算字符串的 MD5 小写十六进制摘要。
func md5Hex(s string) string {
	h := md5.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

// MakeNonce 生成 32 位随机十六进制字符串，供 Digest 鉴权作为 nonce。
func MakeNonce() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "0123456789abcdef0123456789abcdef"
	}
	return hex.EncodeToString(b[:])
}

// MakeChallenge 生成 401 响应的 WWW-Authenticate 头内容；basic 为真时输出 Basic 挑战。
func MakeChallenge(realm string, basic bool, nonce string) string {
	if basic {
		return `Basic realm="` + realm + `"`
	}
	return `Digest realm="` + realm + `",nonce="` + nonce + `"`
}

// ParseAuthorization 只去掉官方 Parser 允许的头部空白，再按首个空格分隔方案和凭据。
// 方案名区分大小写，额外空格属于凭据，不能在 Basic 解码前去掉。
func ParseAuthorization(header string) (authType string, params map[string]string, basicUser, basicPass string, err error) {
	header = strings.Trim(header, authWhitespace)
	if header == "" {
		return "", nil, "", "", ErrBadAuthHeader
	}
	typ, rest, ok := strings.Cut(header, " ")
	if !ok {
		return "", nil, "", "", ErrBadAuthHeader
	}
	authType = typ
	if typ == "Basic" {
		u, p, err := parseBasic(rest)
		return "Basic", nil, u, p, err
	}
	if typ == "Digest" {
		p := parseDigestParams(rest)
		return "Digest", p, "", "", nil
	}
	return typ, nil, "", "", ErrBadAuthHeader
}

// decodeBase64Av 按 ffmpeg av_base64_decode 规则解码 Base64（对齐官方 ZLToolKit decodeBase64）。
// 遇 '=' 即停止（忽略填充后的附加字节）；对 4 余 1 的尾随字符不产生字节且不报错；表外字符整体失败。
func decodeBase64Av(in string) ([]byte, error) {
	const b64Map = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	var table [256]int8
	for i := range table {
		table[i] = -1
	}
	for i := range b64Map {
		table[b64Map[i]] = int8(i)
	}

	var out []byte
	var bits uint32
	var count int

	for i := 0; i < len(in); i++ {
		ch := in[i]
		if ch == '=' {
			break
		}
		val := table[ch]
		if val < 0 {
			return nil, ErrBadAuthHeader
		}
		bits = (bits << 6) | uint32(val)
		count++
		if count == 4 {
			out = append(out, byte(bits>>16), byte(bits>>8), byte(bits))
			bits = 0
			count = 0
		}
	}
	switch count {
	case 2:
		out = append(out, byte(bits>>4))
	case 3:
		out = append(out, byte(bits>>10), byte(bits>>2))
	}
	return out, nil
}

// parseBasic 解码 Base64 得到用户名与密码。
// 对齐官方行为：采用 av_base64_decode；按冒号 split 并过滤空段，仅取前两段为用户名和密码，少于两段则失败。
func parseBasic(raw string) (user, pass string, err error) {
	data, err := decodeBase64Av(raw)
	if err != nil {
		return "", "", ErrBadAuthHeader
	}
	parts := strings.Split(string(data), ":")
	var nonEmpty []string
	for _, p := range parts {
		if p != "" {
			nonEmpty = append(nonEmpty, p)
		}
	}
	if len(nonEmpty) < 2 {
		return "", "", ErrBadAuthHeader
	}
	return nonEmpty[0], nonEmpty[1], nil
}

// parseDigestParams 先按 Parser 去掉键值两端的普通空白，再按 RtspSession 去掉空格和引号。
// 官方按不区分大小写的原键排序后写入结果，同名键后者覆盖前者，孤立键的值为空。
// 每个字段只保留排序最后的原键，避免对整个头排序，总耗时与头长度成正比。
func parseDigestParams(raw string) map[string]string {
	params := make(map[string]string)
	lastKey := make(map[string]string)
	for part := range strings.SplitSeq(raw, ",") {
		key, value, _ := strings.Cut(part, "=")
		key = strings.ToLower(strings.Trim(key, authWhitespace))
		name := strings.Trim(key, " \"")
		if name == "" || key < lastKey[name] {
			continue
		}
		lastKey[name] = key
		params[name] = strings.Trim(strings.Trim(value, authWhitespace), " \"")
	}
	return params
}

// CalcDigestResponse 计算预期的 Digest 响应值；注意按官方源码怪癖，无论请求方法为何，HA2 均取 DESCRIBE。
// 允许超长参数：包含 RFC 2617 Digest 鉴权所必需的 6 项参数（username, realm, password, nonce, uri, encrypted）。
func CalcDigestResponse(username, realm, password, nonce, uri string, encrypted bool) string {
	ha1 := password
	if !encrypted {
		ha1 = md5Hex(username + ":" + realm + ":" + password)
	}
	ha2 := md5Hex("DESCRIBE:" + uri)
	return md5Hex(ha1 + ":" + nonce + ":" + ha2)
}

// VerifyDigest 校验 Digest 凭据是否与正确密码匹配。
func VerifyDigest(params map[string]string, realm, nonce, goodPwd string, encrypted bool) error {
	if params["realm"] != realm {
		return ErrAuthFailed
	}
	if params["nonce"] != nonce {
		return ErrAuthFailed
	}
	user := params["username"]
	uri := params["uri"]
	resp := params["response"]
	if user == "" || uri == "" || resp == "" {
		return ErrAuthFailed
	}
	expected := CalcDigestResponse(user, realm, goodPwd, nonce, uri, encrypted)
	if !strings.EqualFold(expected, resp) {
		return ErrAuthFailed
	}
	return nil
}

// VerifyBasic 校验 Basic 凭据是否与正确密码匹配。
func VerifyBasic(pass, goodPwd string) bool {
	return pass == goodPwd
}
