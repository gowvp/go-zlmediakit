package scenarios

import (
	"encoding/binary"

	"github.com/gowvp/go-zlmediakit/conformance/harness"
	w "github.com/gowvp/go-zlmediakit/conformance/scenarios/rtmpwire"
)

// MP3 用传统音频头，采样率 44100 Hz、16 位、单声道。
const (
	mp3ID   = 2
	mp3Head = 0x2e
)

// codecScripts 用相同的真实输入检查三种视频和 MP3 的播放包、配置包、元数据及相对时间。
func codecScripts() []rtmpCase {
	audio := append([]byte{mp3Head}, w.MP3Sample()...)
	var scripts []bridgeCase
	for _, name := range []string{"av01", "vp08", "vp09"} {
		key, inter := w.VPxSample(name)
		id := binary.BigEndian.Uint32([]byte(name))
		pre := []bridgeMsg{dmsg(metaOf(float64(id), mp3ID))}
		if name == "av01" {
			pre = append(pre, vmsg(0, w.Cat([]byte("\x90av01\x81\x00\x0c\x00"), key[2:14])))
		}
		key = append([]byte("\x91"+name), key...)
		inter = append([]byte("\xa1"+name), inter...)
		scripts = append(scripts, bridgeCase{name: name + "_mp3", pre: append(pre,
			vmsg(0, key), amsg(0, audio), amsg(26, audio), vmsg(40, inter), amsg(52, audio), vmsg(80, inter)),
			live: []bridgeMsg{amsg(104, audio), vmsg(120, key), amsg(130, audio), vmsg(160, inter)}})
	}
	scripts = append(scripts, bridgeCase{name: "mp3", pre: []bridgeMsg{
		dmsg(metaOf(0, mp3ID)), amsg(0, audio), amsg(26, audio), amsg(52, audio)}, live: []bridgeMsg{amsg(78, audio)}})
	return casesOf(scripts)
}

// codecEdgeScripts 只等一次播放结果，既能观察被拒绝的推流，也能检查后续合法帧能否恢复。
func codecEdgeScripts() []rtmpCase {
	key, inter := w.VPxSample("av01")
	var scripts []bridgeCase
	for _, b := range []struct {
		name    string
		payload []byte
	}{
		{"empty", nil}, {"short", []byte("\x91av")}, {"header_only", []byte("\x90av01")},
		{"obu_overflow", []byte("\x91av01\x0a\xff\x7f\x00")}, {"missing_config", append([]byte("\x91av01"), key...)},
	} {
		scripts = append(scripts, bridgeCase{name: b.name, once: true, pre: []bridgeMsg{
			dmsg(metaOf(0x61763031, codecIDAAC)), amsg(0, w.AACConfig()), vmsg(0, b.payload),
			vmsg(40, append([]byte("\x91av01"), key...)), amsg(40, w.AACFrame()),
			vmsg(80, append([]byte("\xa1av01"), inter...)), amsg(80, w.AACFrame()),
		}})
	}
	return casesOf(scripts)
}

// codecGroups 用相同脚本分别覆盖原包直通、增强封装和传统封装，避免只验证透传。
func codecGroups() []RTMPGroup {
	run := plain(codecScripts, maskServerName())
	remux := harness.StartOptions{ExtraOverlays: bridgeOverlays("rtmp", "directProxy", "0")}
	legacy := harness.StartOptions{ExtraOverlays: bridgeOverlays("rtmp", "directProxy", "0", "rtmp", "enhanced", "0")}
	return []RTMPGroup{
		{Name: "TestRTMP_codecsDirect", Start: harness.StartOptions{ExtraOverlays: bridgeOverlays()}, Run: run},
		{Name: "TestRTMP_codecs", Start: remux, Run: run},
		{Name: "TestRTMP_codecsLegacy", Start: legacy, Run: run},
		{Name: "TestRTMP_codecsEdge", Start: remux, Run: plain(codecEdgeScripts, maskServerName())},
	}
}
