# HEVC / H.265 播放验收

国标 PS/RTP 的媒体列表即使显示 H.265 已就绪，也不能据此断定 RTSP 可以播放：
播放描述必须包含 VPS、SPS、PPS，且接收端能够解码完整视频。国标播放快照须在接收锁内复制这三份参数，避免播放描述读到后续关键帧更新的数据。

## 可重复验证

```sh
ZLM_TARGET=go GOFLAGS=-race go test -count=1 -v -timeout 5m ./conformance -run '^TestRTP_GBHEVCPlayback$'
ZLM_TARGET=go go test -count=1 -v -timeout 5m ./conformance -run '^Test(HEVCPlaybackSources|HEVCLegacyWire)$'
ZLM_TARGET=oracle ZLM_ORACLE_PLATFORM=linux/arm64 ZLM_REQUIRE_DOCKER=1 go test -count=1 -v -timeout 5m ./conformance -run '^Test(RTP_GBHEVCPlayback|HEVCPlaybackSources|HEVCLegacyWire)$'
```

在支持 Docker 的 Linux/amd64 主机可以将 ZLM_ORACLE_PLATFORM 换成 linux/amd64。
测试覆盖国标 TCP/UDP 来源、真实 AAC / 默认静音 / 无音轨，普通 RTSP、RTMP 和国标来源的固定软件及 Apple 硬件编码视频。各播放入口真实解码 50 帧，校验 SDP 三份 NAL 并实际从 HTTP-FLV 读到 hvcC 和编码帧。传统封装单独从 RTMP 及 HTTP-FLV 原始消息提取 NAL 后解码，不能把此结果误作第三方播放器兼容性保证。

## 与参考实现的关系

- ZLMediaKit 的 H265Track 只在 VPS/SPS/PPS 齐全时就绪，并由这三份数据生成 SDP。RTMP 序列头分别通过 Enhanced HEVC FourCC hvc1 或传统扩展 codec ID 12 携带 hvcC。
- MediaMTX 依赖 gortsplib 的 H265 format，SDP 提取同一组 VPS/SPS/PPS。其 gortmplib 使用 hvc1 Enhanced 序列头及标准的四字节 NAL 长度，支持声明 HEVC 能力的 RTMP 客户端。MediaMTX 没有 HTTP-FLV 输出。
- Go-ZLM 保持默认 `rtmp.enhanced=1`，不把 H.265 假冒 H.264，不转码。旧客户端若不能识别 Enhanced HEVC，应使用支持该格式的客户端或其他已支持协议。既有 `rtmp.enhanced=0` 是按需启用传统 codec 12 封装的兼容选项，不保证旧 VLC 或 FFmpeg 支持该扩展。

所谓通过测试均指表中实际解码或协议数据验证；不能据此断言未实测的真实硬件设备、操作系统、客户端版本一定兼容。


## 对照实测边界

在 macOS ARM64 宿主用 FFmpeg 9.0.2、Go 本机进程和固定官方 Linux/ARM64 镜像复验。国标六种输入组合的首次对照均完成 50 帧；严格检测的 Go 竞态复验仍全部通过。追加软硬编六种输入的严选测试时，Go 的全部出口均完成真实解码。官方容器的 RTSP/UDP 在五种输入出现参考图像 POC 缺失，其他出口仍各完成 50 帧，原样保留失败结果，未放宽断言。该观察不能判定官方原生进程是否也有问题，容器的 UDP 转发是其中一个可能因素。两种格式的 FLV 原始消息检查独立于这些 UDP 失败。
