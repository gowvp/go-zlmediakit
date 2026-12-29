# 录制和播放的边界回归

默认转码能否保留原音，取决于服务等音频的时间。回溯文件和连续录像也可能相差最后一帧。下面给出复现实验和判断方法。仅看成功响应、包数或容器时长无法区分这些情况。

## 运行

在仓库根目录执行。实测主机为 macOS arm64，Go 1.28rc1、FFmpeg 9.0.2。官方进程使用固定镜像的 linux/amd64 变体 `cc867b`，另用 linux/arm64 复查原来的转码差异。测试台分配隔离的工作目录、端口和录像文件。

```bash
# 只在更新首片金样时执行，三次输出的 SHA256 必须相同。
for n in 1 2 3; do
  ZLM_TARGET=oracle ZLM_REQUIRE_DOCKER=1 ZLM_RECORD=1 go test -p 1 -count=1 -v ./conformance -run '^TestRecordSegment$' || exit 1
  shasum -a 256 testdata/golden/conformance/TestRecordSegment.json
done

# 在两个服务上执行同一组真实推流、点播和落盘检查。
for target in oracle go; do
  ZLM_TARGET="$target" ZLM_REQUIRE_DOCKER=1 go test -p 1 -parallel 1 -count=1 -v -timeout 18m ./conformance \
    -run '^Test(MP4Write_.*|AV1ClockPhase|Record_.*|RecordMatrix.*|RecordSegment.*|RTMPResume)$' || exit 1
done

# 组件直写和 RTP 收包分别验证，不能代替网络录制。
go test -p 1 -count=1 -race -cover -v ./internal/record ./internal/rtp ./internal/rtspserver
```

## 默认 FFmpegSource 转码的第一片 TS

[两组用例](../conformance/record_segment_test.go)生成 25 秒、256×144、15 fps 的 H.264 和单声道 44100 Hz AAC。复查原样片的 SHA256 为 `80a134b89abc5ec1bea9ff4c1e9db3b0dbbb5b3a81a7484d25edfb92d775a4bd`。调用 `addFFmpegSource` 时不指定转码模板，设置 `enable_hls=1`、`enable_mp4=0`、`hls.segDur=1`。默认编码器等到第 250 帧才切换 GOP，因此首片约 16.6 秒。用例同时捕获真实 RTMP 和首个完整 TS，分别解码。按显示顺序比较前 250 帧全部 YUV420 字节的逐帧摘要。两端各自的 250 帧都和实收 RTMP 相同。

| 同源实测 | 采样率 | AAC 包数 | 单声道 PCM 样点 | 16 位峰值 |
|---|---:|---:|---:|---:|
| 两端捕获的 RTMP，含后一个 GOP 的十帧视频 | 44100 Hz | 753 | 771072 | 10088 |
| 两端默认等待 1000 ms 的首片 TS | 8000 Hz | 130 | 133120 | 13 |
| 两端仅改为等待 10000 ms 的首片 TS | 44100 Hz | 715 | 732160 | 10088 |

原始对照中 Go 曾录到 44100 Hz、716 包。本次默认等待时，Go 的第一帧约 3.36 秒才到。官方和 Go 都会在轨道检查时移除已超过 `general.wait_audio_track_data_ms` 且还没收到数据的音轨。只剩视频且 `protocol.add_mute_audio=1` 时会添加 128 ms 一包的静音轨。旧官方 TS 的 130 个音频包全部与 [muteADTS](../internal/media/mute_data.go) 的 361 字节相同，SHA256 为 `4d967cb0ef721f670b2a9a238805512f6cd7835909e79940af533f5a3527b840`。默认等待可能丢掉转协议的原音，RTMP 直读仍有原音。代码位置为上游 `src/Common/MediaSink.cpp` 和 [Sink.dropIdleAudio](../internal/media/sink.go)。只在对照用例里延长等待，服务默认值保持不变。

**视频摘要差异**。两份历史日志中 x264 分别用了 1 个和 4 个编码线程。在同一个 arm64 官方镜像里对同一文件仅改变 `-threads:v`，第一组逐帧匹配原官方首片，第二组逐帧匹配原 Go 首片。两组恰从第 15 帧开始有 236 帧摘要不同。比较的是解码画面，压缩产生的像素差不能据此判断丢帧。

```bash
# 在独立样本目录生成输入文件，FFmpeg 版本和编码线程数会影响结果。
ffmpeg -v error -f lavfi -i testsrc2=size=256x144:rate=15 -f lavfi -i sine=sample_rate=44100 \
  -t 25 -c:v libx264 -preset ultrafast -g 15 -threads:v 4 -c:a aac source.mp4

# 在固定的 linux/arm64 官方镜像内对该文件做两次转码，只改变视频线程数。
for n in 1 4; do
  ffmpeg -v error -i source.mp4 -c:a aac -strict -2 -ar 44100 -ab 48k \
    -c:v libx264 -threads:v "$n" -f flv "t$n.flv" || exit 1
done
```

## 事件回溯与点播

[TestRecord_fmp4](../conformance/record_fmp4_test.go) 在换片后继续等到双轨都多收到至少 8 帧，调用 `startRecordTask`，传入 `back_ms=3000` 和 `forward_ms=0`。下表是一次实际运行的记录，时间单位为毫秒。每次请求前后视频和音频的累计计数均为 102 和 97。首个视频包都是关键帧，首个音频包 PTS 均为 0。

| 服务 | 封装 | 请求时刻 UTC+8 | 请求耗时 | 事件视频帧和首末 PTS | 连续末片视频帧和首末 PTS | 两片音频 |
|---|---|---|---:|---|---|---|
| 官方 | 分片 | 09:42:29.640327 | 1.124 | 3 帧 0..133 | 4 帧 0..200 | 8 包 0..163 |
| 官方 | 普通 | 09:42:38.819697 | 1.044 | 3 帧 0..133 | 4 帧 0..200 | 8 包 0..163 |
| Go | 分片 | 09:44:30.215868 | 0.912 | 4 帧 0..200 | 4 帧 0..200 | 8 包 0..163 |
| Go | 普通 | 09:44:32.961492 | 0.905 | 4 帧 0..200 | 4 帧 0..200 | 8 包 0..163 |

官方 `MultiMediaSourceMuxer::startRecord` 把历史帧交给 `MP4Muxer`，事件结束时 `closeMP4` 直接清空轨道。连续录像的 `MP4Recorder` 则先调用 `flush`。Go [MP4Muxer.Close](../internal/record/mp4muxer.go) 会在收尾时写出有可解码内容的最后一帧。相同累计计数及同一进程内两种文件的对照支持这个解释。保留 Go 的末帧。

[TestRecordMatrixVOD](../conformance/record_matrix_test.go) 保持同一条 RTSP 连接。纯视频跳转 10、5.3 和 2 秒分别到达 10、6 和 2 秒，通过实际解码的画面亮度检查。双轨点播发送 PAUSE 后开始录制，观察 4.6 秒静默，再恢复到原有播放进度。已排队的视频包不得越过恢复位置。下表使用从 0 起算的源 AAC 包序号。

| 服务 | 暂停处视频/音频计数 | 恢复 Range 起点 | 命中源片 | 末包 PTS | 原载荷解码样点 | 默认 MP4 解码样点 |
|---|---|---:|---|---:|---:|---:|
| 官方 | 13 / 24 | 0.00 s | 0..61 | 1394 ms | 63488 | 63390 |
| Go | 27 / 23 | 0.47 s | 1..60 | 1370 ms | 61440 | 61396 |

两端的 AAC 内容均连续命中源片，间距最大 24 ms。默认播放的 PCM 与原 AAC 逐样点比较，分别仅裁尾 98 和 44 个样点。本轮末包差 24 ms。原先的 164 ms 和 93 ms 观察仍保留，首轮缺少完整包日志，无法证实它们有相同的唯一原因。

## 扩展录制与关闭

- [RTMP 写入](../conformance/mp4write_test.go) 包含常规 9 项、AAC 配置 8 项和异常八声道 1 项。[RTSP 写入](../conformance/mp4write_ext_test.go) 包含 VP8、VP9、AV1、JPEG、MP2V 和 MP2A。两端都实跑这 24 项。
- JPEG 接收轨道先用三帧学习宽高和帧率，转协议只接收实际输出的帧。固定输入 10 帧，成片从 7 帧、235 ms 恢复为与官方相同的 4 帧、110 ms。MP2V 从 30 秒未落盘恢复为 15 帧、928 ms，支持 RFC 2250 的 T 位扩展头。
- [MP2V 直写](../internal/record/extcodec_test.go) 的源 DTS 为 0、66、133 ms。修复前片内为 0、0、67 ms，FFmpeg 退出 0 但报 `non monotonically increasing dts`。现在 15 帧逐一对齐原始时钟，末帧 933 ms。仅在 MP2V 分片路径对相对时钟的输入整体平移 1 ms，避开 0 表示未初始化的约定。
- AV1 的 RTP 时钟每帧前进 9000 刻度。实测 SR 为 1738822311，首三个 RTP 为 1738822221、1738831221、1738840221，换算出的毫秒间隔为 99、100。另一轮 SR 为 2099272224，首三个 RTP 为 2099272044、2099281044、2099290044，间隔为 100、99。第一个间隔折算成 1 ms 后，落盘时间线分别为 0、1、101…801 和 0、1、100…800，总长 891 和 890 ms。只承认这两条完整时间线，单包漂移或长度不同都会失败。
- 普通 H.264、H.265 双轨样片在两端都是 30 个视频包。FFmpeg 9.0.2 默认解出 29 帧，缺显示序第 2 帧，部分输出有非单调 DTS 诊断。`-ignore_editlist 1` 时 30 帧逐帧等于源片。保留默认播放的实际缺帧记录。
- 两轮同名发布同时打开 MP4、HLS-fMP4、fMP4 和 TS，HTTPS、WSS 分别解码后关闭并检查注销。另一路 18 秒有限源跨过 15 秒保活窗口，两个索引出现 `ENDLIST`，约 10 秒后目录消失。
- `REC-005` 和 `CFG-030` 保持未勾。官方主进程的录制类型只有 0 至 4，在线流传 5 返回 `code=-1`、`result=false`、`msg=start record failed`。`FlvRecorder` 的 C API 与示例入口不属于本项目范围。默认 `getServerConfig` 无 `record.filePath`，路径键是 `protocol.mp4_save_path`，默认 `./mp4_root`。

## RTSP MP2V 重排画面的默认播放

[TestMP2VBFrames](../conformance/mp2v_bframes_test.go) 生成 320×240、15 fps 的 30 帧 MPEG-2 样片，使用 `-bf 2 -g 12 -threads 1`，按原编码经 RTSP/TCP 推送。测试取回普通 MP4，在 FFmpeg 默认处理编辑列表的条件下，按显示顺序比较每帧原始像素和实际显示时钟。两次时间基转换允许 1 ms 取整误差。

```bash
# 固定官方版核实原有缺陷，Go 版要求显示全部 30 帧。
for target in oracle go; do
  ZLM_TARGET="$target" ZLM_REQUIRE_DOCKER=1 go test -p 1 -parallel 1 -count=1 -v ./conformance -run '^TestMP2VBFrames$' || exit 1
done
```

| 路径 | 压缩包 | 默认实解 | 前四帧显示时间（ms） | 编辑列表时长 |
|---|---:|---:|---|---:|
| 官方、修复前 Go | 30 | 28 | 0、201、267、333 | 2066 ms |
| 修复后 Go | 30 | 30 | 0、67、133、200 | 2000 ms |

样片 SHA256 为 `f5064e1b0ca876693bcab7690ecc437dc42310389caceb790fba7c9f0d116383`。前四个包的显示序号是 0、3、1、2。通用解码时间推算器尚未得到重排深度，开头暂用显示时间作为解码时间。后续的相对时间修正压缩了第一个间隔，末两包 PTS 2166 和 2100 ms 又落在编辑列表之外。两端原录像取回的编码载荷与源片均相同，共 158338 字节。忽略编辑列表只能用于定位问题。

普通 MP4 写入时保留原始 90 kHz 刻度和图像类型。仅当 B 帧与时间回退一致且重排后解码时间严格递增，才在收尾时恢复时间表。用相邻 RTP 刻度的有符号差处理回绕。两次线性扫描复用样本表，额外工作空间为常数。无 B 帧、缺失原始刻度、其他编码和分片路径不使用这次重建。

实测 FFplay 的 30 帧校验值与原片逐帧一致。IINA 的 libmpv v0.41.0 使用无界面输出，播放至结尾，显示和解码丢帧计数均为 0。末帧显示时间为 1933 ms，ffprobe 报告的轨道时长为 1999 ms。固定官方版的 28 帧结果仍作为差异保留。
