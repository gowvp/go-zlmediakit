package webrtc

import (
	pion "github.com/pion/webrtc/v4"
)

// NewAPI 按 [rtc] 配置构造 pion API，供后续 WebRTC 传输层挂载。
func NewAPI(settings Settings) (*pion.API, error) {
	m := &pion.MediaEngine{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		return nil, err
	}
	se := pion.SettingEngine{}
	if err := settings.ApplySettingEngine(&se); err != nil {
		return nil, err
	}
	return pion.NewAPI(pion.WithMediaEngine(m), pion.WithSettingEngine(se)), nil
}
