package rtmpmedia

import (
	"time"

	"github.com/gowvp/go-zlmediakit/internal/media"
	"github.com/gowvp/go-zlmediakit/internal/rtmp"
)

// FrameSink 接收解复用出的轨道与帧，由 Muxer 或测试桩实现。
type FrameSink interface {
	OnTrack(t media.Track)
	OnFrame(f media.Frame) error
	OnTracksDone()
}

// Demuxer 把 RTMP 音视频包解为轨道和帧，行为与官方 RtmpDemuxer 在本卡编码范围内一致。
type Demuxer struct {
	cfg       Config
	sink      FrameSink
	meta      map[string]any
	hasMeta   bool
	videoDec  rtmpVideoDecoder
	audioDec  rtmpAudioDecoder
	clock     func() time.Time
	tracksOut bool
	// videoSeen、audioSeen 记录对应轨道是否已经产出过帧（H.264、H.265 的配置包也会产出参数集帧）。
	// 没有元数据时官方要等每条轨道都收到过帧才算轨道齐全，只有配置包的 AAC 还不算。
	videoSeen, audioSeen bool
	audioAt              time.Time // 音频轨建出的时间，音频迟迟没有帧时用来判断要不要不再等它
}

type rtmpVideoDecoder interface {
	Track() media.Track
	Input(pkt *rtmp.Packet) error
}

type rtmpAudioDecoder interface {
	Track() media.Track
	Input(pkt *rtmp.Packet) error
}

// NewDemuxer 创建解复用器，clock 为 nil 时用系统时间。
func NewDemuxer(cfg Config, sink FrameSink, clock func() time.Time) *Demuxer {
	if clock == nil {
		clock = time.Now
	}
	return &Demuxer{cfg: cfg, sink: sink, clock: clock}
}

// LoadMetaData 从 onMetaData 初始化轨道声明；返回是否从元数据里识别到音视频。
func (d *Demuxer) LoadMetaData(val any) bool {
	meta, ok := loadMetaFromAMF(val)
	if !ok {
		return false
	}
	d.meta, d.hasMeta = meta, true
	d.tryVideoFromMeta()
	d.tryAudioFromMeta()
	if d.videoDec != nil || d.audioDec != nil {
		d.finishTracks()
	}
	return d.videoDec != nil || d.audioDec != nil
}

// tryVideoFromMeta 根据元数据里的 videocodecid 创建视频解复用器。
func (d *Demuxer) tryVideoFromMeta() {
	if d.videoDec != nil || !d.hasMeta {
		return
	}
	codec := videoCodecFromMeta(d.meta["videocodecid"])
	if codec == media.CodecInvalid {
		return
	}
	d.makeVideoDecoder(codec, metaBitRate(d.meta["videodatarate"]))
}

// tryAudioFromMeta 根据元数据里的 audiocodecid 创建音频解复用器。
func (d *Demuxer) tryAudioFromMeta() {
	if d.audioDec != nil || !d.hasMeta {
		return
	}
	codec := audioCodecFromMeta(d.meta["audiocodecid"])
	if codec == media.CodecInvalid {
		return
	}
	spec := audioSpec{
		rate:     amfInt(d.meta["audiosamplerate"]),
		channels: 1,
		bits:     amfInt(d.meta["audiosamplesize"]),
		bitRate:  metaBitRate(d.meta["audiodatarate"]),
	}
	if amfBool(d.meta["stereo"]) {
		spec.channels = 2
	}
	if spec.bits == 0 {
		spec.bits = 16
	}
	d.makeAudioDecoder(codec, spec)
}

// InputRtmp 输入一条 RTMP 包并解成帧写入 sink；返回错误表示这路推流应当断开。
func (d *Demuxer) InputRtmp(pkt *rtmp.Packet) error {
	switch pkt.Type {
	case rtmp.TypeVideo:
		return d.inputVideo(pkt)
	case rtmp.TypeAudio:
		return d.inputAudio(pkt)
	}
	return nil
}

// inputVideo 处理视频包：还没有视频轨时先按包头识别编码并建轨（编码不认识就不建，等下一个包再试），再把包交给视频解复用器。
func (d *Demuxer) inputVideo(pkt *rtmp.Packet) error {
	if d.videoDec == nil {
		if err := checkFirstVideoPacket(pkt.PayloadBytes()); err != nil {
			return err
		}
		if codec := parseVideoPayload(pkt.PayloadBytes()).codec; codec != media.CodecInvalid {
			d.makeVideoDecoder(codec, 0)
		}
	}
	if d.videoDec == nil {
		return nil
	}
	if err := d.videoDec.Input(pkt); err != nil {
		return err
	}
	d.maybeFinishTracksFromPackets()
	return nil
}

// checkFirstVideoPacket 按官方 parseVideoRtmpPacket 的长度校验检查还没建出视频轨时收到的视频包：
// 空包不行，带增强标志的包要比 5 字节的增强头更长，否则官方抛异常、推流连接被断开。
func checkFirstVideoPacket(p []byte) error {
	if len(p) == 0 || (p[0]&0x80 != 0 && len(p) <= enhancedHeaderSize) {
		return errShortVideoPacket
	}
	return nil
}

// inputAudio 处理音频包：还没有音频轨时先按包头识别编码并建轨，再把包交给音频解复用器。
func (d *Demuxer) inputAudio(pkt *rtmp.Packet) error {
	if d.audioDec == nil {
		id := rtmpAudioCodecID(pkt.PayloadBytes())
		codec := audioCodecFromMeta(float64(id))
		if codec == media.CodecInvalid && id == rtmpCodecExAudio {
			codec = media.CodecOpus
		}
		d.makeAudioDecoder(codec, audioSpec{
			rate:     rtmpAudioSampleRate(pkt.PayloadBytes()),
			channels: rtmpAudioChannels(pkt.PayloadBytes()),
			bits:     rtmpAudioSampleBit(pkt.PayloadBytes()),
		})
	}
	if d.audioDec == nil {
		return nil
	}
	if err := d.audioDec.Input(pkt); err != nil {
		return err
	}
	d.maybeFinishTracksFromPackets()
	return nil
}

// holdingFrames 说明解复用器正在等轨道齐全：没有有效元数据、音视频轨都已建出、还没宣布齐全。
// 这段时间产出的帧要先留着，等齐全之后再按官方顺序补发，和官方 MediaSink 缓存未就绪帧一致。
func (d *Demuxer) holdingFrames() bool {
	return !d.hasMeta && !d.tracksOut && d.videoDec != nil && d.audioDec != nil
}

// audioWaited 判断音频这一侧是否已经可以不再等：收到过音频帧，或者音频轨建出后超过
// general.wait_audio_track_data_ms 仍没有帧（官方此时直接丢掉音频轨，只带视频就绪）。
func (d *Demuxer) audioWaited() bool {
	return d.audioSeen || d.clock().Sub(d.audioAt) > d.cfg.Sink.WaitAudioData
}

// maybeFinishTracksFromPackets 在无有效 onMetaData 时，音视频解复用器都就绪后触发 onAllTrackReady 等价逻辑。
func (d *Demuxer) maybeFinishTracksFromPackets() {
	if d.tracksOut || d.hasMeta {
		return
	}
	if d.videoDec == nil || d.audioDec == nil || !d.videoSeen || !d.audioWaited() {
		return
	}
	if !trackMediaReady(d.videoDec.Track()) {
		return
	}
	d.finishTracks()
}

// makeVideoDecoder 按编码创建视频解复用器并登记轨道；bitRate 是推流端声明的码率（bit/s），没声明为 0，
// 要在轨道登记之前设好，和官方先 setBitRate 再 addTrack 的顺序一致。
func (d *Demuxer) makeVideoDecoder(codec media.CodecID, bitRate int) {
	emit := func(f media.Frame) error {
		d.videoSeen = true
		return d.sink.OnFrame(f)
	}
	switch codec {
	case media.CodecH264:
		d.videoDec = newH264Decoder(emit, d.clock)
	case media.CodecH265:
		d.videoDec = newH265Decoder(emit, d.clock)
	case media.CodecAV1:
		fps, _ := d.meta["framerate"].(float64)
		d.videoDec = &vpxDecoder{track: media.NewAV1Track(fps, d.clock), emit: emit}
	case media.CodecVP8, media.CodecVP9:
		fps, _ := d.meta["framerate"].(float64)
		d.videoDec = &vpxDecoder{track: media.NewVPxTrack(codec, fps, d.clock), emit: emit}
	default:
		return
	}
	setTrackBitRate(d.videoDec.Track(), bitRate)
	d.sink.OnTrack(d.videoDec.Track())
}

// audioSpec 是建音频轨时用到的参数：采样率、声道数、采样位数，以及推流端声明的码率（bit/s，没声明为 0）。
type audioSpec struct {
	rate, channels, bits, bitRate int
}

// makeAudioDecoder 按编码与采样参数创建音频解复用器。
func (d *Demuxer) makeAudioDecoder(codec media.CodecID, spec audioSpec) {
	emit := func(f media.Frame) error {
		d.audioSeen = true
		return d.sink.OnFrame(f)
	}
	switch codec {
	case media.CodecAAC:
		dec, err := newAACDecoder(emit, d.clock)
		if err != nil {
			return
		}
		d.audioDec = dec
	case media.CodecG711A, media.CodecG711U:
		dec, err := newG711Decoder(codec, emit, d.clock)
		if err != nil {
			return
		}
		d.audioDec = dec
	case media.CodecMP3:
		d.audioDec = &rawAudioDecoder{track: media.NewMP3Track(spec.rate, spec.channels, d.clock), emit: emit}
	case media.CodecOpus:
		d.audioDec = newOpusDecoder(emit, d.clock)
	default:
		return
	}
	setTrackBitRate(d.audioDec.Track(), spec.bitRate)
	d.audioAt = d.clock()
	d.sink.OnTrack(d.audioDec.Track())
}

// finishTracks 首次就绪时通知 sink 轨道已齐。
func (d *Demuxer) finishTracks() {
	if d.tracksOut {
		return
	}
	d.tracksOut = true
	d.sink.OnTracksDone()
}

// Tracks 返回当前已创建的轨道（ready 参数暂未过滤未就绪轨道）。
func (d *Demuxer) Tracks() []media.Track {
	var out []media.Track
	if d.videoDec != nil {
		out = append(out, d.videoDec.Track())
	}
	if d.audioDec != nil {
		out = append(out, d.audioDec.Track())
	}
	return out
}
