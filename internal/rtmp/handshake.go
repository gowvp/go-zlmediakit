package rtmp

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"math/rand/v2"
)

// 握手各部分的固定尺寸，来自 RTMP 握手规范。
const (
	// handshakePlain 是 C0/S0 里表示“明文握手”的版本号，服务端只认这一个。
	handshakePlain = 3

	// handshakeBlock 是 C1、S1、C2、S2 每一块的长度：4 字节时间、4 字节零（或版本）、1528 字节随机数据。
	handshakeBlock = 1536

	// c0c1Size 是服务端开始应答所需的最少字节数：1 字节 C0 加整块 C1。
	c0c1Size = 1 + handshakeBlock

	// schemaSize 是复杂握手里 key 块和 digest 块各自的长度。
	schemaSize = 764

	// digestSize 是 HMAC-SHA256 摘要的长度。
	digestSize = 32

	// digestOffsetSize 是 digest 块开头的“偏移”字段长度。
	digestOffsetSize = 4

	// fpKeyLen 是校验 C1 摘要时用的 Flash Player 密钥长度（前 30 字节是固定文字）。
	fpKeyLen = 30

	// fmsKeyS1Len 是计算 S1 摘要时用的 FMS 密钥长度（前 36 字节是固定文字）。
	fmsKeyS1Len = 36

	// fmsKeyS2Len 是计算 S2 密钥时用的 FMS 密钥长度（整个 68 字节）。
	fmsKeyS2Len = 68

	// handshakeAlphabetLen 是随机填充用的字符表里实际会取到的字符个数：
	// 官方版的字符表是 46 个字符，但取模时少算了一个，最后一个字符永远取不到。
	handshakeAlphabetLen = 45
)

// handshakeAlphabet 是 S1、S2 随机数据取字符的字符表，和官方版一致，抓包里能看到这串固定文字的片段。
const handshakeAlphabet = "simple-rtmp-server-winlin-winterserver@126.com"

// errHandshakeVersion 表示 C0 不是明文握手的版本号。
var errHandshakeVersion = errors.New("rtmp: 只支持明文握手(0x03)")

// fmsKey 是 Adobe Flash Media Server 的 68 字节密钥：前 36 字节用来算 S1 摘要，整个用来算 S2 的密钥。
var fmsKey = []byte{
	0x47, 0x65, 0x6e, 0x75, 0x69, 0x6e, 0x65, 0x20, 0x41, 0x64, 0x6f, 0x62, 0x65, 0x20, 0x46, 0x6c,
	0x61, 0x73, 0x68, 0x20, 0x4d, 0x65, 0x64, 0x69, 0x61, 0x20, 0x53, 0x65, 0x72, 0x76, 0x65, 0x72,
	0x20, 0x30, 0x30, 0x31, // Genuine Adobe Flash Media Server 001
	0xf0, 0xee, 0xc2, 0x4a, 0x80, 0x68, 0xbe, 0xe8, 0x2e, 0x00, 0xd0, 0xd1, 0x02, 0x9e, 0x7e, 0x57,
	0x6e, 0xec, 0x5d, 0x2d, 0x29, 0x80, 0x6f, 0xab, 0x93, 0xb8, 0xe6, 0x36, 0xcf, 0xeb, 0x31, 0xae,
}

// fpKey 是 Flash Player 的 62 字节密钥：前 30 字节用来校验 C1 摘要。
var fpKey = []byte{
	0x47, 0x65, 0x6e, 0x75, 0x69, 0x6e, 0x65, 0x20, 0x41, 0x64, 0x6f, 0x62, 0x65, 0x20, 0x46, 0x6c,
	0x61, 0x73, 0x68, 0x20, 0x50, 0x6c, 0x61, 0x79, 0x65, 0x72, 0x20, 0x30, 0x30, 0x31, // Genuine Adobe Flash Player 001
	0xf0, 0xee, 0xc2, 0x4a, 0x80, 0x68, 0xbe, 0xe8, 0x2e, 0x00, 0xd0, 0xd1, 0x02, 0x9e, 0x7e, 0x57,
	0x6e, 0xec, 0x5d, 0x2d, 0x29, 0x80, 0x6f, 0xab, 0x93, 0xb8, 0xe6, 0x36, 0xcf, 0xeb, 0x31, 0xae,
}

// hmacSHA256 返回用 key 对 data 计算的 HMAC-SHA256。
func hmacSHA256(key, data []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(data)
	return m.Sum(nil)
}

// randomBlock 返回 n 个取自握手字符表的随机字节。
func randomBlock(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = handshakeAlphabet[rand.IntN(handshakeAlphabetLen)]
	}
	return b
}

// digestPosition 按 digest 块的前 4 个字节算出摘要在块内的起始位置：4 个字节相加，对可放置范围取模。
func digestPosition(block []byte) int {
	sum := 0
	for _, b := range block[:digestOffsetSize] {
		sum += int(b)
	}
	return digestOffsetSize + sum%(schemaSize-digestSize-digestOffsetSize)
}

// withoutDigest 返回 data 去掉 pos 开始的 32 字节摘要后的副本，用来重新计算摘要。
func withoutDigest(data []byte, pos int) []byte {
	out := make([]byte, 0, len(data)-digestSize)
	out = append(out, data[:pos]...)
	return append(out, data[pos+digestSize:]...)
}

// matchC1Digest 检查 C1 里 digest 块（从 blockStart 开始）中的摘要是否正确，正确时返回摘要。
func matchC1Digest(c1 []byte, blockStart int) ([]byte, bool) {
	pos := blockStart + digestPosition(c1[blockStart:blockStart+schemaSize])
	got := c1[pos : pos+digestSize]
	want := hmacSHA256(fpKey[:fpKeyLen], withoutDigest(c1, pos))
	return got, bytes.Equal(got, want)
}

// serverHandshake 根据客户端发来的 C0+C1 生成服务端的 S0+S1+S2。
// C1 的第 5 到 8 字节全为 0 走简单握手；否则先按 schema0 再按 schema1 校验摘要，
// 校验通过走复杂握手，两种布局都不通过就退回简单握手（官方版也是这样，不会拒绝连接）。
func serverHandshake(c0c1 []byte) ([]byte, error) {
	if c0c1[0] != handshakePlain {
		return nil, errHandshakeVersion
	}
	c1 := c0c1[1:c0c1Size]
	if bytes.Equal(c1[4:8], []byte{0, 0, 0, 0}) {
		return simpleReply(c1), nil
	}
	// schema0 是 key 块在前、digest 块在后；schema1 相反。
	for _, schema := range [...]struct{ digestBlock, scheme int }{{8 + schemaSize, 0}, {8, 1}} {
		if digest, ok := matchC1Digest(c1, schema.digestBlock); ok {
			return complexReply(schema.scheme, digest), nil
		}
	}
	return simpleReply(c1), nil
}

// simpleReply 生成简单握手的应答：S0=3，S1=时间 0、零字段 0、随机数据，S2 原样回显 C1。
func simpleReply(c1 []byte) []byte {
	out := make([]byte, 0, 1+2*handshakeBlock)
	out = append(out, handshakePlain)
	out = append(out, make([]byte, 8)...)
	out = append(out, randomBlock(handshakeBlock-8)...)
	return append(out, c1...)
}

// complexReply 生成复杂握手的应答。scheme 是客户端使用的布局（0 或 1），c1Digest 是 C1 里的摘要。
// S1 带有自己的摘要（用 FMS 密钥算），S2 的最后 32 字节是用 C1 摘要派生出的密钥算出的摘要。
func complexReply(scheme int, c1Digest []byte) []byte {
	s1 := randomBlock(handshakeBlock)
	clear(s1[:4])
	copy(s1[4:8], []byte{0x04, 0x05, 0x00, 0x01})
	block := 8
	if scheme == 0 {
		block += schemaSize
	}
	pos := block + digestPosition(s1[block:block+schemaSize])
	copy(s1[pos:], hmacSHA256(fmsKey[:fmsKeyS1Len], withoutDigest(s1, pos)))

	s2 := randomBlock(handshakeBlock)
	s2Key := hmacSHA256(fmsKey[:fmsKeyS2Len], c1Digest)
	copy(s2[handshakeBlock-digestSize:], hmacSHA256(s2Key, s2[:handshakeBlock-digestSize]))

	out := make([]byte, 0, 1+2*handshakeBlock)
	out = append(out, handshakePlain)
	out = append(out, s1...)
	return append(out, s2...)
}
