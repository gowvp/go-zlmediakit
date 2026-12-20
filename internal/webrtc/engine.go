package webrtc

import (
	"math"
	"math/bits"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/nack"
	pion "github.com/pion/webrtc/v4"
)

const (
	// maxNackWindow 是 Pion 允许的最大窗口，避免序号回绕后无法判定新旧。
	maxNackWindow = 1 << 15
	// minReceiveWindow 是 Pion 接收位图存放一个 uint64 需要的最小窗口。
	minReceiveWindow = 64
)

// NewAPI 按配置创建独立的传输实例，和共享端口会话使用同一组反馈选项。
func NewAPI(settings Settings) (*pion.API, error) {
	var se pion.SettingEngine
	if err := settings.ApplySettingEngine(&se); err != nil {
		return nil, err
	}
	return transportAPI(se, settings, nil)
}

// transportAPI 保留调用者设置的 ICE 端口和角色，把收发拦截器绑定到实际会话。
func transportAPI(se pion.SettingEngine, settings Settings, flow *rtcFlow) (*pion.API, error) {
	m := &pion.MediaEngine{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		return nil, err
	}
	ir := &interceptor.Registry{}
	if flow != nil {
		ir.Add(flow)
	}
	if err := configureFeedback(m, ir, settings); err != nil {
		return nil, err
	}
	return pion.NewAPI(pion.WithMediaEngine(m), pion.WithSettingEngine(se), pion.WithInterceptorRegistry(ir)), nil
}

// nackWindow 向上取到 Pion 接受的二次幂，避免截断时丢掉配置窗口内的包。
func nackWindow(size uint32) uint16 {
	size = min(maxNackWindow, max(1, size))
	return 1 << bits.Len32(size-1)
}

// configureFeedback 把发送重传和接收缺包分别交给 Pion，保留报告、统计和多路扩展。
// REMB 与 TWCC 互斥，固定码率反馈由发布会话按视频包到达时间发送。
func configureFeedback(me *pion.MediaEngine, ir *interceptor.Registry, s Settings) error {
	gen := []nack.GeneratorOption{
		nack.GeneratorSize(max(minReceiveWindow, nackWindow(s.NackMaxSize))),
		nack.GeneratorMaxNacksPerPacket(uint16(min(s.NackMaxCount, math.MaxUint16))),
	}
	resp := []nack.ResponderOption{nack.ResponderSize(nackWindow(s.MaxRtpCacheSize))}
	if s.MaxRtpCacheSize == 0 {
		resp = append(resp, nack.ResponderStreamsFilter(func(*interceptor.StreamInfo) bool { return false }))
	}
	ir.Add(&retransmitLimit{size: s.MaxRtpCacheSize, ms: s.MaxRtpCacheMS})
	if err := pion.ConfigureNackWithOptions(me, ir, gen, resp...); err != nil {
		return err
	}
	if err := pion.ConfigureRTCPReports(ir); err != nil {
		return err
	}
	if err := pion.ConfigureSimulcastExtensionHeaders(me); err != nil {
		return err
	}
	if err := pion.ConfigureStatsInterceptor(ir); err != nil {
		return err
	}
	if s.RembBitRate != 0 {
		return nil
	}
	if err := pion.ConfigureTWCCHeaderExtensionSender(me, ir); err != nil {
		return err
	}
	return pion.ConfigureTWCCSender(me, ir)
}
