package rtp

import (
	"encoding/hex"
	"encoding/json"
	"reflect"
	"testing"
	"unicode/utf8"
)

// itemSummary 把接收报告块整理成金样里的 JSON 形状。
func itemSummary(it ReportItem) map[string]any {
	return map[string]any{
		"ssrc": it.SSRC, "fraction": it.Fraction, "cumulative": it.Cumulative, "seq_cycles": it.SeqCycles,
		"seq_max": it.SeqMax, "jitter": it.Jitter, "last_sr_stamp": it.LastSR, "delay_since_last_sr": it.DelaySinceLastSR,
	}
}

// itemsSummary 整理接收报告块列表，空列表是 [] 而不是 null。
func itemsSummary(items []ReportItem) []any {
	out := make([]any, 0, len(items))
	for _, it := range items {
		out = append(out, itemSummary(it))
	}
	return out
}

// xrSummary 补充 XR 包的类型相关字段。
func xrSummary(p *RTCPPacket, m map[string]any) {
	m["bt"], m["xr_ssrc"], m["block_length"] = p.XRBlockType, p.SSRC, p.XRBlockLength
	switch p.XRBlockType {
	case XRBlockRRTR:
		m["ntpmsw"], m["ntplsw"] = p.NtpMSW, p.NtpLSW
	case XRBlockDLRR:
		items := make([]any, 0, len(p.DLRR))
		for _, it := range p.DLRR {
			items = append(items, map[string]any{"ssrc": it.SSRC, "lrr": it.LRR, "dlrr": it.DLRR})
		}
		m["items"] = items
	case XRBlockTargetBitrate:
		items := make([]any, 0, len(p.TargetBitrate))
		for _, it := range p.TargetBitrate {
			items = append(items, map[string]any{"spatial_layer": it.Spatial, "temporal_layer": it.Temporal, "target_bitrate": it.Bitrate})
		}
		m["items"] = items
	}
}

// summarize 把解析结果整理成和探针金样一致的形状。
func summarize(p *RTCPPacket) map[string]any {
	m := map[string]any{"pt": p.PT, "count": p.Count, "version": p.Version, "padding": p.Padding, "size": p.Size}
	switch p.PT {
	case RTCPTypeSR:
		m["ssrc"], m["ntpmsw"], m["ntplsw"], m["rtpts"] = p.SSRC, p.NtpMSW, p.NtpLSW, p.RTPStamp
		m["packet_count"], m["octet_count"], m["items"] = p.PacketCount, p.OctetCount, itemsSummary(p.Items)
	case RTCPTypeRR:
		m["ssrc"], m["items"] = p.SSRC, itemsSummary(p.Items)
	case RTCPTypeSDES:
		chunks := make([]any, 0, len(p.Chunks))
		for _, c := range p.Chunks {
			cm := map[string]any{"ssrc": c.SSRC, "type": c.Type, "txt_len": c.TxtLen}
			if c.Text != nil {
				cm["text"] = string(c.Text)
			}
			chunks = append(chunks, cm)
		}
		m["chunks"] = chunks
	case RTCPTypeRTPFB, RTCPTypePSFB:
		m["ssrc"], m["ssrc_media"] = p.SSRC, p.MediaSSRC
		if p.FCIInvalid {
			m["fci_throws"] = true
		} else {
			m["fci"] = hex.EncodeToString(p.FCI)
		}
	case RTCPTypeBYE:
		ssrcs := make([]any, 0, len(p.ByeSSRCs))
		for _, s := range p.ByeSSRCs {
			ssrcs = append(ssrcs, s)
		}
		m["ssrcs"], m["reason"] = ssrcs, p.Reason
		if !utf8.ValidString(p.Reason) {
			m["reason_binary"] = true
		}
	case RTCPTypeXR:
		xrSummary(p, m)
	}
	return m
}

// TestOracleRTCPParse 对照官方 RtcpHeader::loadFromBytes：合法的 SR、RR、SDES、BYE、反馈、XR，
// 以及长度越界、数量字段不符、截断、未知类型、XR block_length 越界、随机报文，解析出的包和字段都要一致。
func TestOracleRTCPParse(t *testing.T) {
	for _, c := range loadGolden(t, "rtp_rtcp").Cases {
		t.Run(c.Name, func(t *testing.T) {
			var in struct {
				Hex string `json:"hex"`
			}
			var want struct {
				Packets []any `json:"packets"`
			}
			mustUnmarshal(t, c.Input, &in)
			mustUnmarshal(t, c.Expect, &want)
			data, err := hex.DecodeString(in.Hex)
			if err != nil {
				t.Fatal(err)
			}
			got := make([]any, 0)
			for _, p := range ParseRTCP(data) {
				raw, err := json.Marshal(summarize(p))
				if err != nil {
					t.Fatal(err)
				}
				var v any
				mustUnmarshal(t, raw, &v)
				got = append(got, v)
			}
			got, want.Packets = normalizeBye(t, got, want.Packets)
			if !reflect.DeepEqual(got, want.Packets) {
				t.Fatalf("输入 %s\n得到 %s\n官方 %s", in.Hex, mustMarshal(t, got), mustMarshal(t, want.Packets))
			}
		})
	}
}

// normalizeBye 处理两处已知的、不属于对外效果的差异，只作用于 BYE 包，其余字段仍逐项比较：
//  1. 官方解析 BYE 时对 ssrc[1] 这个 1 个元素的数组用下标 i 访问，编译器据此认为最多循环一次，
//     于是多于 1 个 SSRC 的 BYE 只处理第一个，count 被修正成 1（未定义行为的偶然结果，BYE 的内容只用于日志）。
//     Go 版按报文内容完整解析；这种包只比较 pt、版本、填充、长度，并要求官方给出的 SSRC 是 Go 版的前缀。
//  2. 原因文本含非 UTF-8 字节时，jsoncpp 与 encoding/json 的转义方式不同，没法逐字比较，这时不比较原因文本。
func normalizeBye(t *testing.T, got, want []any) ([]any, []any) {
	t.Helper()
	if len(got) != len(want) {
		return got, want
	}
	for i := range got {
		g, gok := got[i].(map[string]any)
		w, wok := want[i].(map[string]any)
		if !gok || !wok || g["pt"] != float64(RTCPTypeBYE) {
			continue
		}
		if _, binary := g["reason_binary"]; binary || len(g["ssrcs"].([]any)) > len(w["ssrcs"].([]any)) {
			delete(g, "reason")
			delete(w, "reason")
		}
		delete(g, "reason_binary")
		gs, ws := g["ssrcs"].([]any), w["ssrcs"].([]any)
		if len(gs) > len(ws) {
			if !reflect.DeepEqual(gs[:len(ws)], ws) {
				t.Fatalf("BYE 的 SSRC 前缀不一致：%v / %v", gs, ws)
			}
			g["ssrcs"], g["count"] = ws, w["count"]
		}
	}
	return got, want
}

// mustMarshal 把值编码成 JSON 文本用于报错信息，编码失败直接让测试失败。
func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("编码 JSON 失败：%v", err)
	}
	return b
}
