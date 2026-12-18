# 对照测试媒体样片

本目录存放体积很小的固定样片，供后续录制、HLS、点播等 conformance 用例使用。总量控制在 2MB 以内。

## 文件说明

| 文件 | 内容 |
|------|------|
| `h264_aac.mp4` | H.264 + AAC，约 2 秒，320×240 |
| `h265_aac.mp4` | H.265 + AAC，约 2 秒，320×240 |
| `g711_alaw.wav` | G.711 A-law 单声道 8kHz，约 2 秒 |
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
