package mpegps

// crcTable 是 PSM 末尾 CRC32 用的查表：标准 CRC-32/MPEG-2（多项式 0x04C11DB7，不反转）
// 每个表项做字节序交换，配合“低字节先出”的计算方式，结果以小端写出即等于大端的 MPEG-2 CRC。
var crcTable = func() [256]uint32 {
	var t [256]uint32
	for i := range t {
		c := uint32(i) << 24
		for range 8 {
			if c&0x80000000 != 0 {
				c = c<<1 ^ 0x04C11DB7
			} else {
				c <<= 1
			}
		}
		t[i] = c>>24 | c>>8&0xFF00 | c<<8&0xFF0000 | c<<24
	}
	return t
}()

// crc32 计算 PSM 的校验值，初始值固定为 0xFFFFFFFF。
func crc32(data []byte) uint32 {
	crc := uint32(0xFFFFFFFF)
	for _, b := range data {
		crc = crcTable[(crc^uint32(b))&0xFF] ^ crc>>8
	}
	return crc
}
