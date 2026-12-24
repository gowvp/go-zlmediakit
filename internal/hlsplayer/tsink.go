package hlsplayer

import (
	"bytes"
	"errors"
	"io"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts/codecs"
	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/proxy"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
	"github.com/gowvp/go-zlmediakit/internal/rtmpmedia"
)

// TS 的时基是 90 kHz，代理使用毫秒。AAC-LC 每个访问单元含 1024 个采样。
const (
	ticksPerMS = 90
	aacSamples = 1024
)

// tsToSink 保留跨切片的轨道配置，接收端由上层代理负责关闭。
type tsToSink struct {
	sink     proxy.MediaSink
	mux      *rtmpmedia.Muxer
	video    media.Track
	audio    *media.AACTrack
	writeErr error
}

// newTSToSink 为每次拉流创建独立复用器，避免多路共用轨道。
func newTSToSink(sink proxy.MediaSink) *tsToSink {
	d := &tsToSink{sink: sink}
	d.reset()
	return d
}

// reset 在不连续点丢弃旧轨道，防止给新片段使用旧的参数集。
func (d *tsToSink) reset() {
	d.video, d.audio = nil, nil
	d.mux = rtmpmedia.NewMuxer(rtmpmedia.Config{DirectProxy: true}, func(pkt *rtmp.Packet) {
		if d.writeErr == nil {
			d.writeErr = d.sink.WritePacket(pkt.Type, pkt.Timestamp, pkt.PayloadBytes())
		}
	})
}

// feed 使用同一套解复用逻辑处理内存切片和持续下载的 TS。
func (d *tsToSink) feed(data []byte) error { return d.consumeStream(bytes.NewReader(data)) }

// consumeStream 每次读取一个 PES，先发布轨道信息再输出配置和音视频数据。
func (d *tsToSink) consumeStream(src io.Reader) error {
	rd := &mpegts.Reader{R: src}
	if err := rd.Initialize(); err != nil {
		return err
	}
	first := d.video == nil && d.audio == nil
	for _, t := range rd.Tracks() {
		if err := d.bind(rd, t); err != nil {
			return err
		}
	}
	if d.video == nil && d.audio == nil {
		return errors.New("TS 没有可用的音视频轨道")
	}
	if first {
		if err := d.sink.SetMetaData(d.mux.Metadata()); err != nil {
			d.writeErr = err
			return err
		}
		d.mux.OnTracksDone()
	}
	for d.writeErr == nil {
		err := rd.Read()
		if errors.Is(err, io.EOF) {
			d.mux.Flush()
			break
		}
		if err != nil {
			return err
		}
	}
	return d.writeErr
}

// bind 用 mediacommon 解析 TS 里的音视频，项目的 ReadVideoStream 只处理视频。
func (d *tsToSink) bind(rd *mpegts.Reader, t *mpegts.Track) error {
	switch c := t.Codec.(type) {
	case *codecs.H264:
		if d.video == nil {
			d.video = media.NewH264Track(nil, nil, nil)
			d.mux.OnTrack(d.video)
		}
		rd.OnDataH264(t, d.videoFrame)
	case *codecs.H265:
		if d.video == nil {
			d.video = media.NewH265Track(nil, nil, nil, nil)
			d.mux.OnTrack(d.video)
		}
		rd.OnDataH265(t, d.videoFrame)
	case *codecs.MPEG4Audio:
		if c.SampleRate <= 0 {
			return errors.New("AAC 采样率无效")
		}
		if d.audio == nil {
			cfg, err := c.Config.Marshal()
			if err != nil {
				return err
			}
			d.audio, err = media.NewAACTrack(cfg, nil)
			if err != nil {
				return err
			}
			d.mux.OnTrack(d.audio)
		}
		rd.OnDataMPEG4Audio(t, func(pts int64, aus [][]byte) error { return d.audioFrames(pts, aus, c.SampleRate) })
	}
	return nil
}

// videoFrame 收齐参数集后再送配置包，保留 PTS 和 DTS 的差值以正确播放 B 帧。
func (d *tsToSink) videoFrame(pts, dts int64, au [][]byte) error {
	for _, nal := range au {
		f := media.Frame{Codec: d.video.Codec(), DTS: uint64(max(dts, 0) / ticksPerMS), PTS: uint64(max(pts, 0) / ticksPerMS), Data: nal}
		if f.IsConfig() {
			if _, err := d.video.Input(f); err != nil {
				return err
			}
			if d.video.Ready() {
				d.mux.OnTracksDone()
			}
		} else if err := d.mux.OnFrame(f); err != nil {
			return err
		}
		if d.writeErr != nil {
			return d.writeErr
		}
	}
	d.mux.Flush()
	return d.writeErr
}

// audioFrames 按采样数还原同一 PES 内各帧的毫秒时间，避免多个 AAC 帧共用一个时间戳。
func (d *tsToSink) audioFrames(pts int64, aus [][]byte, rate int) error {
	for i, data := range aus {
		ts := uint64(max(pts, 0)/ticksPerMS) + uint64(i)*aacSamples*1000/uint64(rate)
		if err := d.mux.OnFrame(media.Frame{Codec: media.CodecAAC, DTS: ts, PTS: ts, Data: data}); err != nil {
			return err
		}
		if d.writeErr != nil {
			return d.writeErr
		}
	}
	return nil
}
