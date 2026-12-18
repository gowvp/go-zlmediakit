// Package mpegts 是 MPEG-TS 封装的薄封装：底层用 bluenviron/mediacommon 的解析和写入，
// 这里只暴露服务器需要的两件事——读出 H.264/H.265 视频访问单元，以及写出带 PAT/PMT 的 TS 流。
package mpegts

import (
	"errors"
	"fmt"
	"io"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts/codecs"
)

// ErrNoVideo 表示 TS 流的 PMT 里没有 H.264 或 H.265 视频轨道。
var ErrNoVideo = errors.New("mpegts: 没有 H.264/H.265 视频轨道")

// AccessUnit 是读出的一帧视频：au 里每个元素是一个不带起始码的 NAL。
type AccessUnit struct {
	// PTS、DTS 的单位是 90kHz。
	PTS, DTS int64
	NALUs    [][]byte
}

// ReadVideo 从 r 读完整个 TS 流，把第一路 H.264 或 H.265 视频的每个访问单元交给 onFrame。
// 返回视频编码名（"H264" 或 "H265"）。流被截断时已读出的帧照常回调；读到末尾返回 nil，数据损坏返回错误。
func ReadVideo(r io.Reader, onFrame func(AccessUnit)) (string, error) {
	return ReadVideoStream(r, nil, onFrame)
}

// ReadVideoStream 和 ReadVideo 一样，但在解析完 PAT/PMT、读第一帧之前先调用 onCodec 告知视频编码，
// 边收边解的场景（RTP 收流）要先建轨道再收帧。onCodec 可以为 nil。
func ReadVideoStream(r io.Reader, onCodec func(codec string), onFrame func(AccessUnit)) (string, error) {
	rd := &mpegts.Reader{R: r}
	if err := rd.Initialize(); err != nil {
		return "", fmt.Errorf("mpegts: 解析 PAT/PMT 失败: %w", err)
	}
	cb := func(pts, dts int64, au [][]byte) error {
		onFrame(AccessUnit{PTS: pts, DTS: dts, NALUs: au})
		return nil
	}
	rd.OnDecodeError(func(error) {}) // 个别 PES 解码失败不影响后续帧，直接跳过
	for _, t := range rd.Tracks() {
		switch t.Codec.(type) {
		case *codecs.H264:
			if onCodec != nil {
				onCodec("H264")
			}
			rd.OnDataH264(t, cb)
			return "H264", readAll(rd)
		case *codecs.H265:
			if onCodec != nil {
				onCodec("H265")
			}
			rd.OnDataH265(t, cb)
			return "H265", readAll(rd)
		}
	}
	return "", ErrNoVideo
}

// readAll 反复读取直到流结束：正常读到末尾（io.EOF）返回 nil，其余错误原样返回。
// 底层每次 Read 只处理一个 PES 包，所以必须循环调用。
func readAll(rd *mpegts.Reader) error {
	for {
		if err := rd.Read(); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// VideoWriter 把 H.264 访问单元写成 TS 流，每个关键帧前自动带 PAT/PMT，播放器可以从任意关键帧起播。
type VideoWriter struct {
	w     *mpegts.Writer
	track *mpegts.Track
}

// NewH264Writer 创建只有一路 H.264 视频的 TS 写入器。
func NewH264Writer(out io.Writer) (*VideoWriter, error) {
	track := &mpegts.Track{Codec: &codecs.H264{}}
	w := &mpegts.Writer{W: out, Tracks: []*mpegts.Track{track}}
	if err := w.Initialize(); err != nil {
		return nil, err
	}
	return &VideoWriter{w: w, track: track}, nil
}

// WriteH264 写入一帧；au 里每个元素是一个不带起始码的 NAL，不能为空。
func (v *VideoWriter) WriteH264(pts, dts int64, au [][]byte) error {
	if len(au) == 0 || len(au[0]) == 0 {
		return errors.New("mpegts: 访问单元为空")
	}
	return v.w.WriteH264(v.track, pts, dts, au)
}
