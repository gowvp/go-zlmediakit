package media

// MuxerHost 是流的来源能暴露底层 Muxer 时的可选接口，RTP 外发等能力挂在 Muxer 上。
type MuxerHost interface {
	// Muxer 返回这路流的输出调度器；鉴权或初始化尚未完成时可为 nil。
	Muxer() *Muxer
}

// MuxerFromSource 从注册表里的流取出 Muxer；取不到时返回与官方一致的错误文字。
func MuxerFromSource(src *Source) (*Muxer, error) {
	if h, ok := src.getOrigin().(MuxerHost); ok {
		if m := h.Muxer(); m != nil {
			return m, nil
		}
	}
	return nil, errNoMuxer
}

// errNoMuxer 对应官方 listRtpSender/startSendRtp 里 muxer 为空时的 -400 文案。
var errNoMuxer = muxerFailedError{}

type muxerFailedError struct{}

// Error 返回未取得 muxer 时的固定错误描述。
func (muxerFailedError) Error() string { return "get muxer from media source failed" }
