# 对照测试媒体样片

本目录存放体积很小的固定样片，供后续录制、HLS、点播等 conformance 用例使用。总量控制在 2MB 以内。

## 文件说明

| 文件 | 内容 |
|------|------|
| `h264_aac.mp4` | H.264 + AAC，约 2 秒，320×240 |
| `h265_aac.mp4` | H.265 + AAC，约 2 秒，320×240 |
| `h265_videotoolbox_nob.mp4` | Apple VideoToolbox 硬件编码的 H.265 Main 8-bit，320×240、15fps、3 秒、无 B 帧，仅视频 |
| `g711_alaw.wav` | G.711 A-law 单声道 8kHz，约 2 秒 |
| `opus_48000.opus` | Opus 单声道 48 kHz、523 Hz 正弦波，2 秒，供 WebRTC 逐包比对 |
| `h264_320x240_15.h264` | 裸 H.264（Annex-B），320×240、15fps，2 秒，只有开头一个 IDR |
| `h264_1280x720_30.h264` | 裸 H.264（Annex-B），1280×720、30fps，1 秒 |
| `h265_640x360_25.h265` | 裸 H.265（Annex-B），640×360、25fps，1 秒 |
| `aac_44100.aac`、`aac_48000.aac`、`aac_8000.aac` | 裸 AAC（ADTS），单声道，对应采样率，各 1 秒 |

## 生成命令（需本机 ffmpeg）

在仓库根目录执行：

```bash
cd testdata/media
ffmpeg -y -f lavfi -i testsrc=duration=2:size=320x240:rate=15 -f lavfi -i sine=frequency=440:duration=2 \
  -c:v libx264 -pix_fmt yuv420p -c:a aac -shortest h264_aac.mp4
ffmpeg -y -f lavfi -i testsrc2=duration=2:size=320x240:rate=15 -f lavfi -i sine=frequency=660:duration=2 \
  -c:v libx265 -tag:v hvc1 -c:a aac -shortest h265_aac.mp4
ffmpeg -y -f lavfi -i sine=frequency=800:duration=2 -ac 1 -ar 8000 -c:a pcm_alaw g711_alaw.wav
ffmpeg -f lavfi -i sine=frequency=523:sample_rate=48000:duration=2 -c:a libopus -application audio -f opus opus_48000.opus
# 轨道模型测试用的裸码流（internal/media 的测试读取这些文件）
ffmpeg -y -f lavfi -i testsrc=duration=2:size=320x240:rate=15 -c:v libx264 -pix_fmt yuv420p \
  -x264-params keyint=30:scenecut=0 -bsf:v h264_mp4toannexb -f h264 h264_320x240_15.h264
ffmpeg -y -f lavfi -i testsrc=duration=1:size=1280x720:rate=30 -c:v libx264 -pix_fmt yuv420p \
  -x264-params keyint=30:scenecut=0 -bsf:v h264_mp4toannexb -f h264 h264_1280x720_30.h264
ffmpeg -y -f lavfi -i testsrc=duration=1:size=640x360:rate=25 -c:v libx265 -pix_fmt yuv420p \
  -x265-params keyint=25:log-level=none -f hevc h265_640x360_25.h265
for r in 44100 48000 8000; do
  ffmpeg -y -f lavfi -i sine=frequency=440:duration=1:sample_rate=$r -ac 1 -c:a aac -f adts aac_$r.aac
done
```

## RTP 打包抓包用的样片

ZLM-33 用这些样片经 RTMP 推给官方版，抓 RTSP 的 RTP 包记成金样（`testdata/golden/rtp/packetize`）。生成命令（在 `testdata/media` 下执行）：

```bash
# 一帧四个 slice 的 H.264，用来覆盖「一帧多个 NAL」和 lowLatency
ffmpeg -y -f lavfi -i testsrc=duration=2:size=320x240:rate=15 -c:v libx264 -pix_fmt yuv420p \
  -x264-params keyint=15:scenecut=0:bframes=0:slices=4 -bsf:v h264_mp4toannexb -f h264 h264_slices_320x240_15.h264
# 加噪点的 H.264 / H.265：关键帧和大部分 P 帧超过 1400 字节，覆盖 FU-A / FU 分片；没有 B 帧，ffmpeg 才能直接复制进 FLV
ffmpeg -y -f lavfi -i testsrc2=duration=1:size=320x240:rate=15 -vf noise=alls=8:allf=t -c:v libx264 -crf 32 \
  -pix_fmt yuv420p -x264-params keyint=15:scenecut=0:bframes=0 -bsf:v h264_mp4toannexb -f h264 h264_noisy_320x240_15.h264
ffmpeg -y -f lavfi -i testsrc2=duration=1:size=320x240:rate=15 -vf noise=alls=8:allf=t -c:v libx265 -crf 32 \
  -pix_fmt yuv420p -x265-params keyint=15:scenecut=0:bframes=0:log-level=error -f hevc h265_noisy_320x240_15.h265
# G.711 u-law
ffmpeg -y -f lavfi -i sine=frequency=800:duration=2 -ac 1 -ar 8000 -c:a pcm_mulaw g711_ulaw.wav
```


## HEVC 硬件编码回归样片

在 Apple Silicon 上用实际 VideoToolbox 硬件编码生成，明确禁用软件编码回退。画面为 FFmpeg 合成测试图，不含真实用户素材。在其他平台可直接使用仓库中的固定样片，不需要 Apple 硬件。

```bash
ffmpeg -v error -f lavfi -i testsrc2=size=320x240:rate=15 -t 3 -pix_fmt yuv420p \
  -c:v hevc_videotoolbox -allow_sw 0 -realtime 1 -bf 0 -g 15 -b:v 180k -an \
  -y h265_videotoolbox_nob.mp4
```
