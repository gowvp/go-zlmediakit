package rtmpwire

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

const (
	// HandshakeSize 是 C1、S1、C2、S2 每一段的长度。
	HandshakeSize = 1536

	// schemaSize 是复杂握手里密钥块和摘要块各自的长度。
	schemaSize = 764

	// digestSize 是 HMAC-SHA256 摘要的长度。
	digestSize = 32

	// digestOffsetModulus 是摘要在摘要块里的偏移取模基数：块长减去摘要长度和 4 字节偏移字段。
	digestOffsetModulus = schemaSize - digestSize - 4

	// complexVersion 是复杂握手 C1 里常用的版本字段（Flash Player 的取值）。
	complexVersion = "\x80\x00\x07\x02"
)

// fpKey 是复杂握手里客户端一方用的密钥：前 30 字节签 C1，整串 62 字节签 C2 的密钥。
var fpKey = []byte{
	0x47, 0x65, 0x6E, 0x75, 0x69, 0x6E, 0x65, 0x20, 0x41, 0x64, 0x6F, 0x62, 0x65, 0x20, 0x46, 0x6C,
	0x61, 0x73, 0x68, 0x20, 0x50, 0x6C, 0x61, 0x79, 0x65, 0x72, 0x20, 0x30, 0x30, 0x31,
	0xF0, 0xEE, 0xC2, 0x4A, 0x80, 0x68, 0xBE, 0xE8, 0x2E, 0x00, 0xD0, 0xD1, 0x02, 0x9E, 0x7E, 0x57,
	0x6E, 0xEC, 0x5D, 0x2D, 0x29, 0x80, 0x6F, 0xAB, 0x93, 0xB8, 0xE6, 0x36, 0xCF, 0xEB, 0x31, 0xAE,
}

// fmsKey 是复杂握手里服务端一方用的密钥：前 36 字节签 S1，整串 68 字节签 S2 的密钥。
var fmsKey = []byte{
	0x47, 0x65, 0x6e, 0x75, 0x69, 0x6e, 0x65, 0x20, 0x41, 0x64, 0x6f, 0x62, 0x65, 0x20, 0x46, 0x6c,
	0x61, 0x73, 0x68, 0x20, 0x4d, 0x65, 0x64, 0x69, 0x61, 0x20, 0x53, 0x65, 0x72, 0x76, 0x65, 0x72,
	0x20, 0x30, 0x30, 0x31,
	0xf0, 0xee, 0xc2, 0x4a, 0x80, 0x68, 0xbe, 0xe8, 0x2e, 0x00, 0xd0, 0xd1, 0x02, 0x9e, 0x7e, 0x57,
	0x6e, 0xec, 0x5d, 0x2d, 0x29, 0x80, 0x6f, 0xab, 0x93, 0xb8, 0xe6, 0x36, 0xcf, 0xeb, 0x31, 0xae,
}

const (
	fpKeyPrefix  = 30
	fmsKeyPrefix = 36
)

// hmacSHA256 返回 HMAC-SHA256。
func hmacSHA256(key, data []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(data)
	return m.Sum(nil)
}

// filler 返回长度为 n 的确定性填充数据：同一个 seed 永远得到同样的字节，金样才能稳定。
func filler(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7+3) ^ seed
	}
	return b
}

// SimpleC1 返回简单握手的 C1：时间 0，版本字段全 0，其余是确定性填充。
func SimpleC1() []byte {
	c1 := filler(HandshakeSize, 0x11)
	copy(c1[:8], make([]byte, 8))
	return c1
}

// digestBlockStart 返回摘要块在握手数据里的起始偏移：schema0 摘要块在后，schema1 在前。
func digestBlockStart(schema int) int {
	if schema == 0 {
		return 8 + schemaSize
	}
	return 8
}

// digestPos 按摘要块开头 4 个字节之和取模，算出摘要在整段握手数据里的位置。
func digestPos(hs []byte, schema int) int {
	start := digestBlockStart(schema)
	sum := 0
	for _, b := range hs[start : start+4] {
		sum += int(b)
	}
	return start + 4 + sum%digestOffsetModulus
}

// ComplexC1 返回带有效摘要的复杂握手 C1：schema 为 0 或 1，offset 是摘要在摘要块里的偏移（0～727）。
func ComplexC1(schema, offset int) []byte {
	c1 := filler(HandshakeSize, 0x22)
	copy(c1[:4], make([]byte, 4))
	copy(c1[4:8], complexVersion)
	start := digestBlockStart(schema)
	c1[start], c1[start+1], c1[start+2] = byte(offset/4), byte(offset/4), byte(offset/4)
	c1[start+3] = byte(offset - 3*(offset/4))
	pos := digestPos(c1, schema)
	copy(c1[pos:pos+digestSize], hmacSHA256(fpKey[:fpKeyPrefix], cutDigest(c1, pos)))
	return c1
}

// BadDigestC1 返回版本字段非零、但摘要根本不对的 C1：服务端会先后试 schema0、schema1，都不符就回退成简单握手。
func BadDigestC1() []byte {
	c1 := filler(HandshakeSize, 0x33)
	copy(c1[:4], make([]byte, 4))
	copy(c1[4:8], complexVersion)
	return c1
}

// cutDigest 返回去掉摘要后的 1504 字节。
func cutDigest(hs []byte, pos int) []byte {
	return append(append([]byte{}, hs[:pos]...), hs[pos+digestSize:]...)
}

// HandshakeInfo 是对服务端 S0、S1、S2 的检查结果，会原样写进金样；
// 里面的随机内容不进金样，只记录“是否符合规则”。
type HandshakeInfo struct {
	S0              int    `json:"s0"`
	S1TimeHex       string `json:"s1_time"`
	S1VersionHex    string `json:"s1_version"`
	S1RandomOK      bool   `json:"s1_random_in_alphabet"`
	S1Schema        int    `json:"s1_digest_schema"`
	S2EchoesC1      bool   `json:"s2_echoes_c1"`
	S2DigestValid   bool   `json:"s2_digest_valid"`
	S2PrefixInAlpha bool   `json:"s2_prefix_in_alphabet"`
}

// alphabet 是服务端生成随机填充时用的字符表。
const alphabet = "simple-rtmp-server-winlin-winterserver@126.com"

// inAlphabet 判断 b 里的每个字节都在字符表里。
func inAlphabet(b []byte) bool {
	for _, c := range b {
		if bytes.IndexByte([]byte(alphabet), c) < 0 {
			return false
		}
	}
	return true
}

// InspectHandshake 检查服务端回的 S0+S1+S2（共 1+1536+1536 字节）：c1 是客户端发出的 C1。
func InspectHandshake(resp, c1 []byte) HandshakeInfo {
	s1, s2 := resp[1:1+HandshakeSize], resp[1+HandshakeSize:]
	info := HandshakeInfo{
		S0: int(resp[0]), S1TimeHex: hex.EncodeToString(s1[:4]), S1VersionHex: hex.EncodeToString(s1[4:8]),
		S1RandomOK: inAlphabet(s1[8:]), S1Schema: -1, S2EchoesC1: bytes.Equal(s2, c1),
	}
	for schema := range 2 {
		pos := digestPos(s1, schema)
		want := hmacSHA256(fmsKey[:fmsKeyPrefix], cutDigest(s1, pos))
		if bytes.Equal(s1[pos:pos+digestSize], want) {
			info.S1Schema = schema
			break
		}
	}
	info.S2DigestValid = s2DigestValid(s2, c1)
	info.S2PrefixInAlpha = inAlphabet(s2[:8])
	return info
}

// s2DigestValid 检查复杂握手的 S2：末尾 32 字节是 HMAC(HMAC(fmsKey, C1 摘要), S2 前 1504 字节)。
// C1 里找不到有效摘要（简单握手、坏摘要）时一律为假。
func s2DigestValid(s2, c1 []byte) bool {
	for schema := range 2 {
		pos := digestPos(c1, schema)
		if !bytes.Equal(c1[pos:pos+digestSize], hmacSHA256(fpKey[:fpKeyPrefix], cutDigest(c1, pos))) {
			continue
		}
		key := hmacSHA256(fmsKey, c1[pos:pos+digestSize])
		return bytes.Equal(s2[HandshakeSize-digestSize:], hmacSHA256(key, s2[:HandshakeSize-digestSize]))
	}
	return false
}
