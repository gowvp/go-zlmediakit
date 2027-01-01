# 国标无人观看回调迟到误关流

## 问题与证据

在同一台 Mac 上使用测试端生成 H.264/AAC PS，真实 TCP RTP 推流、真实 FFmpeg 解码的 RTSP/RTMP 客户端、独立 Hook 接收器及独立服务端口。未连接任何真实摄像头。

场景：初始 RTSP 播放结束，等最后一个读者离开后的无人观看延迟；接收 `on_stream_none_reader` 后故意阻塞 6 秒才回复 `{"code":0,"close":true}`。在这个等待窗口启动新的 RTSP 与 RTMP 播放器，通过实际 `getMediaList.readerCount` 确认两种读者进入，再验证 8 秒播放的实际视频解码及 `getRtpInfo.exist`。

|版本|配置延迟|实际无人回调等待|新增读者登记耗时|RTSP/RTMP 解码帧|最终 RTP 来源|
|---|---:|---:|---:|---:|---|
|Go-ZLM v0.1.4 b4da0f9|3s|缩短复现|104ms|95 / 97|被误关闭|
|C++ 官方固定 Docker 镜像|3s|缩短对照|107ms|120 / 120|在线|
|Go-ZLM 修复后|3s|缩短复验|108ms|121 / 120|在线|
|Go-ZLM v0.1.4 b4da0f9|30s|30.004s|107ms|110 / 111|被误关闭|
|C++ 官方固定 Docker 镜像|30s|30.026s|105ms|120 / 120|在线|
|Go-ZLM 修复后|30s|30.002s|106ms|121 / 120|在线|

C++ 镜像：`zlmediakit/zlmediakit@sha256:40559c9d9c6c46407dab6dca40f5a7bd17a125e3a59e2eef9b991e64a45f47fb`。3 秒用于缩短复现及自动回归，不是默认值；30 秒按默认配置另行复测。旧版服务器日志在迟到的 Hook 应答后显示 `RTP 推流器移除 reason="close media"`，新观众断流。修复后两个新观众全部离开，3 秒计时及第二次无人观看通知仍生效，最终正常关闭，通知恰好两次。

## 最小修复

`internal/rtpserver/process.go` 的 `onNoneReader` 原本在收到 close=true 后直接调用 `p.detach(ErrShutdown)`，沿用了已过时的无人状态。

它改成 `src.Close(false)`，和 RTMP、RTSP 发布源的已有实现一致：回复返回后按当前全部协议合计的观看人数重新判断，只有确实无人观看才继续调用原来的 `origin.Close → Process.detach`。原来的来源身份检查保留；调用的还是回调开始时捕获的 Source，旧 RTP 服务移除时 Manager 仍要求服务指针完全相同，不会通过同名键关闭替换源。无读者及强制关闭等原有资源回收路径不变，不新增收包、发包或播放热路径判断。

并发单测验证回调期间新增观众、同名源替换、显式强制关闭，以及 `mp4_as_player=1` 录像作为观看者时的保留；未开启 `mp4_as_player` 时 MP4 是否算观众保持原先配置语义。另真实 MP4 测试在等待期间调用 `startRecord` 后连续录制，跨越回执保留在线及录制状态，停止后从录像完成回调获取文件并实际解码，视频22帧、音频71帧采样合格。

## 回归验证

```bash
ZLM_TARGET=go go test ./conformance -run '^TestRTP_GBNoneReaderLate(Close|Recording)$' -count=1
ZLM_TARGET=go ZLM_GB_NONE_READER_FULL_DELAY=1 go test ./conformance -run '^TestRTP_GBNoneReaderLateClose$' -count=1
ZLM_TARGET=oracle ZLM_REQUIRE_DOCKER=1 ZLM_GB_NONE_READER_FULL_DELAY=1 go test ./conformance -run '^TestRTP_GBNoneReaderLateClose$' -count=1
go test -race ./internal/rtpserver ./internal/media ./internal/webapi -count=1
go vet ./internal/rtpserver ./internal/media ./internal/webapi ./conformance
```

原始完整测试日志保留在该独立工作树的 `tmp/gb-none-reader-evidence/`。新分支 `fix/gb-none-reader-race` 未推送、不修改 main 或 v0.1.4 标签。

最终重复回归：加速用例连续两轮均通过，RTMP 120 帧、RTSP 121 帧，第二次无人回调正常关闭。测试发送端仅在已确认新观众完整播放、进入明确预期正常关闭阶段时允许 TCP 断开；提前断开仍判为错误，避免期望的服务关闭被误当作回归。

旧接口金样覆盖国标 RTP UDP/TCP 主动/被动/多路复用、MP4 录制、媒体生命周期及强制关闭、RTMP 迟到回调、直播无人观看和 auto_close，全部通过（`go test ./conformance -run '^Test(RTP_(udpIngest|tcpPassiveIngest|tcpActiveIngest|multiplex)|Record_mp4Flow|Media_lifecycle|RTMPLateClose|Muxer_(noneReaderEvent|autoClose))$' -count=1`）。现有流量统计真实进程测试 `TestTrafficStatsProcess`、相关三个包完整 race、vet、源码门禁均通过。
