package media

import "slices"

// ExtraDataSetter 是 RTMP 解复用写入配置记录时可选调用的接口。
type ExtraDataSetter interface {
	SetExtraData(data []byte)
}

// ParseAVCC 从 avcC 记录里取出 SPS、PPS（均不带起始码）。
func ParseAVCC(extra []byte) (sps, pps []byte) {
	if len(extra) < 7 || extra[0] != 1 {
		return nil, nil
	}
	i := 5
	nSPS := int(extra[i] & 0x1f)
	i++
	for c := 0; c < nSPS && i+2 <= len(extra); c++ {
		ln := int(extra[i])<<8 | int(extra[i+1])
		i += 2
		if ln <= 0 || i+ln > len(extra) {
			return sps, pps
		}
		sps = slices.Clone(extra[i : i+ln])
		i += ln
	}
	if i >= len(extra) {
		return sps, pps
	}
	nPPS := int(extra[i])
	i++
	for c := 0; c < nPPS && i+2 <= len(extra); c++ {
		ln := int(extra[i])<<8 | int(extra[i+1])
		i += 2
		if ln <= 0 || i+ln > len(extra) {
			return sps, pps
		}
		pps = slices.Clone(extra[i : i+ln])
		i += ln
	}
	return sps, pps
}

// LoadAVCC 从 RTMP 序列头里的 avcC 取出 SPS/PPS，标记轨道就绪并更新宽高。
// 原始 avcC 不保存：输出时一律由参数集重新生成，和官方一致。
func (t *H264Track) LoadAVCC(extra []byte) {
	sps, pps := ParseAVCC(extra)
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(sps) > 0 {
		t.sps = sps
	}
	if len(pps) > 0 {
		t.pps = pps
	}
	if t.ready() {
		t.update()
	}
}

// ExtraData 返回 avcC：轨道就绪时一律由当前 SPS、PPS 生成（高档位带 4 字节扩展），
// 不转发推流端的原始记录，和官方 H264Track::getExtraData 一致；没就绪或参数集无效时返回 nil。
func (t *H264Track) ExtraData() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.ready() {
		return nil
	}
	cfg, err := AVCConfig(t.sps, t.pps)
	if err != nil {
		return nil
	}
	return cfg
}

// SetExtraData 从 RTMP 序列头里的 hvcC 取出 VPS/SPS/PPS，标记轨道就绪并更新宽高。
// 原始 hvcC 不保存：输出时一律由参数集重新生成，和官方一致。
func (t *H265Track) SetExtraData(data []byte) {
	vps, sps, pps := ParseHVCC(data)
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(vps) > 0 {
		t.vps = vps
	}
	if len(sps) > 0 {
		t.sps = sps
	}
	if len(pps) > 0 {
		t.pps = pps
	}
	if t.ready() {
		t.update()
	}
}

// ParseHVCC 从 hvcC 记录（HEVCDecoderConfigurationRecord）里取出 VPS、SPS、PPS（均不带起始码）。
func ParseHVCC(extra []byte) (vps, sps, pps []byte) {
	if len(extra) < 23 || extra[0] != 1 {
		return nil, nil, nil
	}
	numArrays := int(extra[22])
	offset := 23
	for a := 0; a < numArrays && offset+3 <= len(extra); a++ {
		nalType := extra[offset] & 0x3F
		numNalus := int(extra[offset+1])<<8 | int(extra[offset+2])
		offset += 3
		for n := 0; n < numNalus && offset+2 <= len(extra); n++ {
			nalLen := int(extra[offset])<<8 | int(extra[offset+1])
			offset += 2
			if nalLen <= 0 || offset+nalLen > len(extra) {
				return vps, sps, pps
			}
			nalData := slices.Clone(extra[offset : offset+nalLen])
			offset += nalLen
			switch nalType {
			case 32: // VPS
				vps = nalData
			case 33: // SPS
				sps = nalData
			case 34: // PPS
				pps = nalData
			}
		}
	}
	return vps, sps, pps
}

// ExtraData 返回 hvcC：轨道就绪时由 VPS、SPS、PPS 生成，和官方 H265Track::getExtraData 一致；
// 没就绪或参数集无效时返回 nil。
func (t *H265Track) ExtraData() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.ready() {
		return nil
	}
	cfg, err := HEVCConfig(t.vps, t.sps, t.pps)
	if err != nil {
		return nil
	}
	return cfg
}

// SetExtraData 保存 AudioSpecificConfig（RTMP AAC 序列头去掉前两字节后的部分）。
func (t *AACTrack) SetExtraData(data []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cfg = slices.Clone(data)
	if len(t.cfg) > 0 {
		if err := t.update(); err != nil {
			return // ASC 无法解析时仍保留 cfg，Ready 与官方一致
		}
	}
}

// ExtraData 返回 ASC。
func (t *AACTrack) ExtraData() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.cfg) == 0 {
		return nil
	}
	return slices.Clone(t.cfg)
}

// SetExtraData 保存 OpusHead 等 Opus 序列头负载。
func (t *OpusTrack) SetExtraData(data []byte) {
	t.extra = slices.Clone(data)
}

// ExtraData 返回与官方 opus_head_save 一致的 19 字节 OpusHead 标准序列头（双声道、48000Hz）。
func (t *OpusTrack) ExtraData() []byte {
	return []byte{
		'O', 'p', 'u', 's', 'H', 'e', 'a', 'd',
		1, 2, 0, 0,
		0x80, 0xbb, 0, 0,
		0, 0, 0,
	}
}
