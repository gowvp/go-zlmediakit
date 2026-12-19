package webrtc

// PadTo4Bytes 把 STUN 属性值长度补齐到 4 字节边界。
// 必须在 uint32 上计算，避免 65533～65535 在 16 位类型上回绕成 0（官方版 CWE-190 修复点）。
func PadTo4Bytes(size uint16) uint32 {
	return (uint32(size) + 3) &^ uint32(3)
}
