package rtmp

// EncodeAMF0 把一串值按 AMF0 编码成消息体：对象的键按字节序排序，和官方版一致。
// 媒体层用它生成要发给播放器的 onMetaData 数据消息。
func EncodeAMF0(vs ...any) []byte {
	return (&amfEncoder{}).encode(vs...).bytes()
}

// DecodeAMF0 把消息体按 AMF0 解码成一串值，直到数据用完；
// 中途出错时返回已经解出来的值和错误，调用方可以按需使用前面的部分。
func DecodeAMF0(b []byte) ([]any, error) {
	dec := newAMFDecoder(b, 0)
	var out []any
	for dec.remain() > 0 {
		v, err := dec.loadValue()
		if err != nil {
			return out, err
		}
		out = append(out, v)
	}
	return out, nil
}
