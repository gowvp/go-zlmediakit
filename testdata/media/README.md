# 对照测试媒体样片

本目录存放体积很小的固定样片，供后续录制、HLS、点播等 conformance 用例使用。总量控制在 2MB 以内。

## 文件说明

| 文件 | 内容 |
|------|------|
| `h264_aac.mp4` | H.264 + AAC，约 2 秒，320×240 |
| `h265_aac.mp4` | H.265 + AAC，约 2 秒，320×240 |
| `g711_alaw.wav` | G.711 A-law 单声道 8kHz，约 2 秒 |

## 生成命令（需本机 ffmpeg）

在仓库根目录执行：

```bash
cd testdata/media
ffmpeg -y -f lavfi -i testsrc=duration=2:size=320x240:rate=15 -f lavfi -i sine=frequency=440:duration=2 \
  -c:v libx264 -pix_fmt yuv420p -c:a aac -shortest h264_aac.mp4
ffmpeg -y -f lavfi -i testsrc2=duration=2:size=320x240:rate=15 -f lavfi -i sine=frequency=660:duration=2 \
  -c:v libx265 -tag:v hvc1 -c:a aac -shortest h265_aac.mp4
ffmpeg -y -f lavfi -i sine=frequency=800:duration=2 -ac 1 -ar 8000 -c:a pcm_alaw g711_alaw.wav
```