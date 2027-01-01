# CHANGELOG

## v0.1.5（2027-01-01）

- 修复 GB28181 RTP 推流在无人观看回调等待期间已有新观众接入，却仍被关闭的问题；回调返回后重新确认观看人数，保持与 ZLMediaKit 一致，不改动现有 API 或 Hook。

## v0.1.4（2027-01-01）

- 新增可选的 `on_traffic_stats` 通道流量回调与 `getTrafficStats` 查询，统计媒体上行与下行，默认关闭，不统计 SIP 信令，保留原有接口和回调行为。
- 支持按 epoch/generation 累计、失败重试和最终回调确认后清理，避免短连接流量遗漏及无连接统计长期占用内存。
- 真实验证 RTMP、RTSP、HTTP-FLV 与 Owl 通道统计联调；千路混合播放经 18 轮稳态压测，开启统计 CPU 中位增幅 4.75%、内存增幅 0.47%。

## v0.1.3（2026-12-30）

- 优化 WebRTC 多人播放的 RTP 数据复用，减少重复内存分配和 CPU 消耗。
- 优化 WebRTC 播放接入和关键帧等待，修复 H.264 多切片画面异常。
- WebRTC RTP 重传缓存默认调整为 512 包，降低内存占用。
- 修复 RTSP UDP 拉流代理、RTP 端口冲突、MP2V 播放时序及 HTTP 字符集切换问题。
- 支持独立 WebRTC 数据通道，补充多协议、跨平台回归和性能对比。

## v0.1.2（2026-12-29）

- 修复 GB28181 UDP PS 转 RTSP 时，合法零起始时钟被误判导致 G.711 音频时间戳回退的问题；保留损坏 PS 拒绝及 UDP 冷历史回放限制。

## v0.1.0（2026-12-25）

首个公开版本，支持独立运行和 Go 进程内接入。以下记录当前功能、已知边界以及验证证据。

## 当前状态

已提供可独立运行的 Go 版 MediaServer，也支持在 Go 进程内嵌入调用。兼容范围及功能完成度以下方「功能清单」和已知差异为准（每项需有测试证据）。官方默认配置项总数以 `config.ini` **184** 键为准（含 `api.secret`）；未显式启用 Go-ZLM 扩展时 `getServerConfig` 响应为 **183** 键（不含 `api.secret`），见 CFG-017、CFG-018。

进度统计（在仓库根目录执行）：

```bash
python3 -c "
import re
from collections import Counter
text = open('CHANGELOG.md', encoding='utf-8').read()
rows = re.findall(r'^- \[( |x)\] ([A-Z]+)-\d{3} .+', text, re.M)
done = sum(1 for s, _ in rows if s == 'x')
total = len(rows)
by = Counter(c for _, c in rows)
print(f'总体: {done}/{total}')
for cat in sorted(by):
    c_done = sum(1 for s, c in rows if c == cat and s == 'x')
    print(f'{cat}: {c_done}/{by[cat]}')
"
```

## 功能清单

每一项对应可独立编写测试、独立验收的行为。带 **★** 为 owl 当前依赖，优先实现。

### CLI 命令行参数

- [x] CLI-001 -h / --help：打印命令行帮助（测试：`internal/cli/cli_test.go`、`conformance/cli_test.go`）
- [x] CLI-002 -d / --daemon：以 Daemon 方式启动（测试：`internal/app/process_test.go`）
- [x] CLI-003 -l / --level：日志等级 LTrace~LError(0~4)（测试：`internal/cli/cli_test.go`）
- [x] CLI-004 -m / --max_day：日志最多保存天数（测试：`internal/cli/cli_test.go`）
- [x] CLI-005 -c / --config：配置文件路径（测试：`internal/app/process_test.go`）
- [x] CLI-006 -s / --ssl：SSL 证书文件或目录（测试：`internal/app/process_test.go`）
- [x] CLI-007 -t / --threads：事件触发线程数（测试：`conformance/env_test.go`）
- [x] CLI-008 --affinity：是否启用 CPU 亲和性（测试：`internal/cli/cli_test.go`）
- [x] CLI-009 -v / --version：显示版本号（测试：`conformance/cli_test.go`）
- [x] CLI-010 --log-slice：日志切片最大个数（测试：`internal/cli/cli_test.go`）
- [x] CLI-011 --log-size：单个日志切片容量(MB)（测试：`internal/cli/cli_test.go`）
- [x] CLI-012 --log-dir：日志保存目录（测试：`internal/app/process_test.go`）

### CFG 配置项

- [x] CFG-001 [api] 章节：HTTP API 相关配置（测试：`internal/config/config_test.go`）
- [x] CFG-002 [cluster] 章节：集群溯源配置（测试：`conformance/cluster_test.go`）
- [x] CFG-003 [ffmpeg] 章节：FFmpeg 外部进程配置（测试：`internal/config/config_test.go`、`internal/ffmpeg/process_test.go`、`conformance/snap_config_test.go`）
- [x] CFG-004 [general] 章节：全局通用配置（测试：`conformance/env_test.go`）
- [x] CFG-005 [hls] 章节：HLS 切片与缓存配置（测试：`internal/hls/env_test.go`、`conformance/hls_test.go`）
- [x] CFG-006 [hook] 章节：Webhook 回调地址（URL 项见 HOOK 分类）（测试：`internal/config/config_test.go`）
- [x] CFG-007 [http] 章节：HTTP 服务与访问控制（测试：`internal/config/config_test.go`）
- [x] CFG-008 [multicast] 章节：组播地址配置（测试：`conformance/cluster_test.go`）
- [x] CFG-009 [protocol] 章节：协议开关与转协议默认项（测试：`conformance/env_test.go`）
- [x] CFG-010 [record] 章节：录制路径与 MP4 选项（测试：`internal/record/recorder_test.go`、`conformance/record_mp4_test.go`）
- [x] CFG-011 [rtc] 章节：WebRTC/ICE/DTLS 配置（测试：`internal/webrtc/config_test.go`）
- [x] CFG-012 [rtmp] 章节：RTMP 服务配置（测试：`conformance/rtmp_test.go`、`conformance/rtmp_runtime_test.go`、`internal/app/rtmp_process_test.go`）
- [x] CFG-013 [rtp] 章节：RTP 全局配置（测试：`internal/config/config_test.go`、`internal/config/ini_test.go`）
- [x] CFG-014 [rtp_proxy] 章节：GB28181/RTP 代理配置（测试：`internal/rtpserver/server_test.go`）
- [ ] CFG-015 [rtsp] 章节：RTSP 服务配置
- [x] CFG-016 [shell] 章节：Shell 调试服务配置（测试：`conformance/shell_test.go`、`internal/shell/server_test.go`、`internal/app/process_test.go`）
- [x] CFG-017 api.secret：默认值启动时替换为随机 32 位串并写回 config.ini（共 184 键）（测试：`internal/config/config_test.go`）
- [x] CFG-018 getServerConfig 响应：返回 183 个键，不包含 api.secret（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`）
- [x] CFG-019 setServerConfig：接受修改并持久化写入 config.ini（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`）
- [x] CFG-020 api.downloadRoot：禁止经 setServerConfig 放宽下载边界（测试：`internal/webapi/webapi_test.go`）
- [x] CFG-021 cluster.origin_url：开启回源后不发缺流通知，拉流无人观看时自动停止回源，本地推流仍发无人观看通知（测试：`conformance/cluster_test.go`、`conformance/rtmp_traffic_test.go`）
- [x] CFG-022 general.streamNoneReaderDelayMS：触发 on_stream_none_reader 的无人观看等待（测试：`conformance/muxer_test.go`）
- [x] CFG-023 general.maxStreamWaitMS：触发 on_stream_not_found 的等流时长（测试：`conformance/rtmp_test.go`）
- [x] CFG-024 general.flowThreshold：on_flow_report 流量阈值(KB)（测试：`conformance/rtmp_edge_test.go`、`conformance/flow_report_test.go`）
- [x] CFG-025 general.mediaServerId：Hook 与集群中的服务器标识（测试：`internal/config/config_test.go`）
- [ ] CFG-026 protocol.modify_stamp：时间戳修正策略
- [x] CFG-027 protocol.enable_audio：默认是否开启音频转协议（测试：`conformance/rtmp_audio_policy_test.go`）
- [x] CFG-028 protocol.auto_close：无人观看是否直接关流（仍通知 Hook，忽略关流回复）（测试：`conformance/muxer_test.go`）
- [x] CFG-029 record.fastStart：MP4 录制 moov 前置(fastStart) ★（测试：`internal/record/recorder_test.go`）
- [ ] CFG-030 record.filePath：MP4 录制路径模板
- [x] CFG-031 http.allow_ip_range：HTTP 接口与文件访问允许 IP 段（测试：`conformance/static_test.go`、`internal/httpx/ip_test.go`、`internal/webapi/webapi_test.go`）
- [x] CFG-033 http.notFound：启动后写入的自定义 404 页面内容（测试：`conformance/static_test.go`）
- [x] CFG-034 rtp_proxy.port：GB28181 RTP 收流端口（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`、`conformance/adjacent_ports_test.go`、`internal/app/adjacent_ports_test.go`）
- [x] CFG-035 rtp_proxy.gop_cache：RTP 收流 GOP 缓存（测试：`internal/rtpserver/env_test.go`、`internal/media/muxer_test.go`）
- [x] CFG-036 rtc.externIP：WebRTC 对外公告 IP（测试：`conformance/webrtc_play_test.go`）
- [x] CFG-037 rtc.icePort：ICE UDP 端口（测试：`conformance/webrtc_turn_test.go`）

### API HTTP 接口

- [x] API-001 HTTP 根路径与静态入口 (/index/)（测试：`conformance/apidiff_inproc_test.go`）
- [x] API-002 添加 FFmpeg 拉流源 (/index/api/addFFmpegSource)（测试：`conformance/ffmpeg_source_test.go`、`internal/webapi/ffmpeg_api_test.go`、`internal/ffmpeg/concurrent_test.go`）
- [x] API-003 为流添加帧探测 (/index/api/addProbe)（测试：`conformance/add_probe_test.go`、`internal/media/muxer_probe_test.go`、`conformance/apidiff_inproc_test.go`、`internal/webapi/media_api_test.go`）
- [x] API-004 添加拉流代理 (/index/api/addStreamProxy) ★（测试：`conformance/stream_proxy_test.go`、`conformance/stream_proxy_live_test.go`、`conformance/owl_media_test.go`、`conformance/rtsp_proxy_udp_test.go`）
- [x] API-005 添加推流代理 (/index/api/addStreamPusherProxy)（测试：`conformance/pusher_proxy_test.go`、`conformance/pusher_peer_test.go`）
- [x] API-006 添加 WebRTC 房间 Keeper (/index/api/addWebrtcRoomKeeper)（测试：`conformance/webrtc_room_test.go`）
- [x] API-007 WebRTC 房间广播消息 (/index/api/broadcastMessage)（测试：`conformance/webrtc_room_test.go`）
- [x] API-008 关闭单路流 (/index/api/close_stream)（测试：`conformance/media_management_test.go`、`conformance/apidiff_inproc_test.go`、`internal/webapi/media_api_test.go`）
- [x] API-009 批量关闭流 (/index/api/close_streams) ★（测试：`conformance/media_management_test.go`、`conformance/apidiff_inproc_test.go`、`internal/webapi/media_api_test.go`、`conformance/owl_media_test.go`）
- [x] API-010 关闭 RTP 收流服务 (/index/api/closeRtpServer) ★（测试：`internal/webapi/rtp_api_test.go`、`testdata/golden/apidiff/`、`conformance/owl_media_test.go`）
- [x] API-011 连接远端 RTP 服务 (/index/api/connectRtpServer)（测试：`internal/webapi/rtp_api_test.go`、`testdata/golden/apidiff/`）
- [x] API-012 删除 WebRTC 会话 (/index/api/delete_webrtc)（测试：`conformance/webrtc_disconnect_test.go`、`conformance/whip_test.go`）
- [x] API-013 删除录制目录 (/index/api/deleteRecordDirectory)（测试：`conformance/record_mp4_test.go`、`internal/webapi/record_delete_test.go`、`conformance/m5_test.go`）
- [x] API-014 删除截图目录 (/index/api/deleteSnapDirectory)（测试：`conformance/snap_delete_test.go`、`internal/webapi/snap_api_test.go`）
- [x] API-015 删除 FFmpeg 拉流源 (/index/api/delFFmpegSource)（测试：`conformance/ffmpeg_source_test.go`、`internal/webapi/ffmpeg_api_test.go`、`internal/ffmpeg/concurrent_test.go`）
- [x] API-016 删除拉流代理 (/index/api/delStreamProxy)（测试：`conformance/stream_proxy_test.go`、`conformance/stream_proxy_live_test.go`、`conformance/rtsp_proxy_udp_test.go`）
- [x] API-017 删除推流代理 (/index/api/delStreamPusherProxy)（测试：`conformance/pusher_proxy_test.go`、`conformance/pusher_peer_test.go`）
- [x] API-018 删除 WebRTC 房间 Keeper (/index/api/delWebrtcRoomKeeper)（测试：`conformance/webrtc_room_test.go`）
- [x] API-019 下载服务器可执行文件 (/index/api/downloadBin)（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`）
- [x] API-020 下载文件 (/index/api/downloadFile)（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`）
- [x] API-021 获取全部会话 (/index/api/getAllSession)（测试：`conformance/media_management_test.go`、`conformance/apidiff_inproc_test.go`、`internal/webapi/media_api_test.go`）
- [x] API-022 获取 API 列表 (/index/api/getApiList)（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`）
- [x] API-023 获取媒体流详情 (/index/api/getMediaInfo)（测试：`conformance/media_tracks_test.go`、`conformance/media_management_test.go`、`conformance/apidiff_inproc_test.go`、`internal/webapi/media_api_test.go`、`conformance/media_loss_test.go`、`internal/webrtc/loss_test.go`、`internal/rtsp/loss_test.go`）
- [x] API-024 获取媒体流列表 (/index/api/getMediaList) ★（测试：`conformance/media_management_test.go`、`conformance/apidiff_inproc_test.go`、`internal/webapi/media_api_test.go`、`conformance/owl_media_test.go`、`conformance/rtp_traffic_test.go`）
- [x] API-025 获取播放器列表 (/index/api/getMediaPlayerList)（测试：`conformance/media_management_test.go`、`conformance/apidiff_inproc_test.go`、`internal/webapi/media_api_test.go`、`conformance/media_players_test.go`、`conformance/media_players_sessions_test.go`、`conformance/media_players_edge_test.go`、`internal/webrtc/viewer_test.go`、`internal/netx/session_test.go`）
- [x] API-026 获取 MP4 录制文件列表 (/index/api/getMP4RecordFile)（测试：`conformance/mp4_vod_test.go`）
- [x] API-027 获取拉流代理信息 (/index/api/getProxyInfo)（测试：`conformance/stream_proxy_test.go`、`conformance/stream_proxy_live_test.go`、`conformance/rtsp_proxy_udp_test.go`）
- [x] API-028 获取推流代理信息 (/index/api/getProxyPusherInfo)（测试：`conformance/pusher_proxy_test.go`、`conformance/pusher_peer_test.go`）
- [x] API-029 获取 RTP 流信息 (/index/api/getRtpInfo)（测试：`internal/webapi/rtp_api_test.go`、`testdata/golden/apidiff/`）
- [x] API-030 获取服务器配置 (/index/api/getServerConfig) ★（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`、`conformance/owl_setup_test.go`）
- [x] API-031 获取实时截图 (/index/api/getSnap) ★（测试：`conformance/snap_test.go`、`internal/webapi/snap_api_test.go`、`conformance/snap_source_test.go`、`conformance/owl_media_test.go`、`conformance/m5_test.go`）
- [x] API-032 获取统计信息 (/index/api/getStatistic)（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`、`conformance/statistic_test.go`）
- [x] API-033 获取线程负载 (/index/api/getThreadsLoad)（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`）
- [x] API-034 获取 WebRTC 代理播放器信息 (/index/api/getWebrtcProxyPlayerInfo)（测试：`conformance/webrtc_proxy_info_test.go`、`conformance/webrtc_advanced_test.go`、`conformance/webrtc_p2p_test.go`、`conformance/webrtc_proxy_pending_test.go`）
- [x] API-035 获取工作线程负载 (/index/api/getWorkThreadsLoad)（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`）
- [x] API-036 查询流是否在线 (/index/api/isMediaOnline)（测试：`conformance/media_management_test.go`、`conformance/apidiff_inproc_test.go`、`internal/webapi/media_api_test.go`）
- [x] API-037 查询是否正在录制 (/index/api/isRecording)（测试：`conformance/record_api_test.go`、`conformance/record_rtmp_test.go`、`conformance/record_live_test.go`）
- [x] API-038 踢掉单个会话 (/index/api/kick_session)（测试：`conformance/media_management_test.go`、`conformance/apidiff_inproc_test.go`、`internal/webapi/media_api_test.go`）
- [x] API-039 批量踢会话 (/index/api/kick_sessions)（测试：`conformance/media_management_test.go`、`conformance/apidiff_inproc_test.go`、`internal/webapi/media_api_test.go`）
- [x] API-040 列出 FFmpeg 拉流源 (/index/api/listFFmpegSource)（测试：`conformance/ffmpeg_source_test.go`、`internal/webapi/ffmpeg_api_test.go`、`internal/ffmpeg/concurrent_test.go`）
- [x] API-041 列出 RTP 发送端 (/index/api/listRtpSender)（测试：`conformance/rtp_sender_test.go`、`conformance/apidiff_test.go`）
- [x] API-042 列出 RTP 收流服务 (/index/api/listRtpServer)（测试：`internal/webapi/rtp_api_test.go`、`testdata/golden/apidiff/`）
- [x] API-043 列出拉流代理 (/index/api/listStreamProxy)（测试：`conformance/stream_proxy_test.go`、`conformance/stream_proxy_live_test.go`、`conformance/rtsp_proxy_udp_test.go`）
- [x] API-044 列出推流代理 (/index/api/listStreamPusherProxy)（测试：`conformance/pusher_proxy_test.go`、`conformance/pusher_peer_test.go`）
- [x] API-045 列出 WebRTC 房间 Keeper (/index/api/listWebrtcRoomKeepers)（测试：`conformance/webrtc_room_test.go`）
- [x] API-046 列出 WebRTC 房间 (/index/api/listWebrtcRooms)（测试：`conformance/webrtc_room_test.go`）
- [x] API-047 加载普通 MP4、带初始化段的分片 MP4、目录或分号列表连续点播 (/index/api/loadMP4File)（测试：`conformance/mp4_vod_test.go`、`conformance/mp4_sequence_test.go`）
- [x] API-048 API 登录：摘要认证与 Cookie (/index/api/login)（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`）
- [x] API-049 API 登出：清除 Cookie (/index/api/logout)（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`）
- [x] API-050 开启 RTP 收流服务 (/index/api/openRtpServer) ★（测试：`internal/webapi/rtp_api_test.go`、`testdata/golden/apidiff/`、`conformance/owl_media_test.go`）
- [x] API-051 开启 RTP 复用收流服务 (/index/api/openRtpServerMultiplex)（测试：`internal/webapi/rtp_api_test.go`、`testdata/golden/apidiff/`）
- [x] API-052 暂停 RTP 超时检查 (/index/api/pauseRtpCheck)（测试：`internal/webapi/rtp_api_test.go`、`testdata/golden/apidiff/`）
- [x] API-053 暂停或恢复拉流代理播放 (/index/api/pauseStream)（测试：`conformance/proxy_remote_test.go`、`conformance/stream_proxy_test.go`）
- [x] API-054 重启服务 (/index/api/restartServer) ★（测试：`internal/app/process_test.go`、`conformance/owl_setup_test.go`）
- [x] API-055 恢复 RTP 超时检查 (/index/api/resumeRtpCheck)（测试：`internal/webapi/rtp_api_test.go`、`testdata/golden/apidiff/`）
- [x] API-056 录制回放跳转时间 (/index/api/seekRecordStamp)（测试：`conformance/mp4_vod_test.go`、`internal/vod/player_test.go`）
- [x] API-057 拉流代理跳转到指定位置 (/index/api/seekStream)（测试：`conformance/proxy_remote_test.go`、`conformance/stream_proxy_test.go`）
- [x] API-058 设置录制回放倍速 (/index/api/setRecordSpeed)（测试：`conformance/mp4_vod_test.go`、`internal/vod/player_test.go`）
- [x] API-059 设置服务器配置 (/index/api/setServerConfig) ★（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`、`conformance/owl_setup_test.go`、`conformance/config_effects_test.go`、`conformance/config_charset_test.go`）
- [x] API-060 设置拉流代理播放倍速 (/index/api/setStreamSpeed)（测试：`conformance/proxy_remote_test.go`、`conformance/stream_proxy_test.go`）
- [x] API-061 开始录制 (/index/api/startRecord) ★（测试：`conformance/record_api_test.go`、`conformance/record_rtmp_test.go`、`conformance/record_live_test.go`、`conformance/owl_media_test.go`、`conformance/m5_test.go`）
- [x] API-062 开始录制任务 (/index/api/startRecordTask)（测试：`conformance/record_api_test.go`、`conformance/record_rtmp_test.go`、`conformance/record_task_test.go`、`internal/record/task_test.go`）
- [x] API-063 开始主动发送 RTP (/index/api/startSendRtp)（支持 from_mp4 按需加载本地录像）（测试：`conformance/rtp_sender_vod_test.go`、`conformance/rtp_sender_media_test.go`、`conformance/apidiff_test.go`、`conformance/rtp_sender_rtcp_test.go`、`conformance/rtp_sender_limit_test.go`）
- [x] API-064 开始被动发送 RTP (/index/api/startSendRtpPassive)（支持 from_mp4 按需加载本地录像）（测试：`conformance/rtp_sender_vod_test.go`、`conformance/rtp_sender_media_test.go`、`conformance/apidiff_test.go`、`conformance/rtp_sender_rtcp_test.go`）
- [x] API-065 开始语音对讲 RTP 发送 (/index/api/startSendRtpTalk)（支持 from_mp4 按需加载本地录像）（测试：`conformance/rtp_sender_vod_test.go`、`conformance/rtp_sender_media_test.go`、`conformance/apidiff_test.go`、`conformance/rtp_sender_talk_close_test.go`）
- [x] API-066 停止录制 (/index/api/stopRecord) ★（测试：`conformance/record_api_test.go`、`conformance/record_rtmp_test.go`、`conformance/record_live_test.go`、`conformance/owl_media_test.go`、`conformance/m5_test.go`）
- [x] API-067 停止发送 RTP (/index/api/stopSendRtp)（测试：`conformance/rtp_sender_test.go`、`conformance/apidiff_test.go`）
- [x] API-068 更新 RTP 服务 SSRC (/index/api/updateRtpServerSSRC)（测试：`internal/webapi/rtp_api_test.go`、`testdata/golden/apidiff/`）
- [x] API-069 获取版本信息 (/index/api/version)（测试：`conformance/apidiff_inproc_test.go`）
- [x] API-070 WebRTC offer/answer 信令及双向对讲 (/index/api/webrtc) ★，支持单次请求指定 ICE 候选、TCP 偏好和 REMB 码率（测试：`conformance/webrtc_args_test.go`、`conformance/webrtc_test.go`、`conformance/webrtc_talk_test.go`、`conformance/owl_setup_test.go`）
- [x] API-071 WHEP 播放 (/index/api/whep)（测试：`conformance/whip_test.go`）
- [x] API-072 WHIP 推流 (/index/api/whip)（测试：`conformance/whip_test.go`）

### HOOK 回调

[混合压力对照](docs/mixed-soak.md)覆盖原业务配置、20 路拉流代理、5 路 GB28181、MP4 录像、HLS-fMP4 和 10 个 WebRTC 播放端（测试：`conformance/mixed_soak_test.go`）。

原型联验见 `conformance/owl_hook_test.go` 的 `TestOwl_9WebHooks`。业务 Setup 配置八个回调，测试另行启用 `on_rtp_server_timeout`。用例通过隔离进程和模拟接收端核对推播鉴权、先播后推、录像成片、保活和无人关流。

- [x] HOOK-001 on_flow_report：流量统计上报，WebRTC 保留 ICE 对端并在达标断开时上报，对讲须有下行订阅，固定官方版实测漏报（测试：`conformance/flow_report_test.go`、`conformance/flow_rtc_test.go`、`conformance/webrtc_talk_test.go`、`internal/httplive/flow_test.go`）
- [x] HOOK-002 on_http_access：HTTP 文件访问鉴权（测试：`conformance/static_test.go`、`internal/httpfile/httpfile_test.go`）
- [x] HOOK-003 on_play：播放鉴权与业务 ★（测试：`conformance/rtmp_test.go`）
- [x] HOOK-004 on_publish：推流鉴权与业务 ★（测试：`conformance/rtmp_test.go`、`conformance/rtmp_replace_test.go`、`conformance/rtmp_mixed_conflict_test.go`、`conformance/rtmp_audio_policy_test.go`）
- [x] HOOK-005 on_record_mp4：MP4 录制完成 ★（测试：`conformance/record_mp4_test.go`、`conformance/record_rtmp_test.go`、`conformance/m5_test.go`）
- [x] HOOK-006 on_record_ts：HLS 切片完成（测试：`internal/hook/record_test.go`、`conformance/hls_test.go`）
- [x] HOOK-007 on_rtp_server_timeout：RTP 收流超时 ★（测试：`internal/hook/media_test.go`、`conformance/rtp_server_test.go`）
- [x] HOOK-008 on_rtsp_auth：RTSP 专属鉴权（测试：`internal/hook/media_test.go`、`conformance/rtsp_auth_test.go`、`conformance/rtsp_auth_replay_test.go`）
- [x] HOOK-009 on_rtsp_realm：RTSP Realm（测试：`internal/hook/media_test.go`、`conformance/rtsp_auth_test.go`、`conformance/rtsp_auth_replay_test.go`）
- [x] HOOK-010 on_send_rtp_stopped：RTP 发送停止（测试：`conformance/rtp_sender_test.go`、`internal/hook/send_rtp_test.go`、`conformance/rtp_sender_rtcp_test.go`、`conformance/rtp_sender_talk_close_test.go`）
- [x] HOOK-011 on_server_exited：进程退出（测试：`internal/hook/hook_test.go`）
- [x] HOOK-012 on_server_keepalive：进程保活 ★（测试：`internal/hook/hook_test.go`、`conformance/statistic_test.go`）
- [x] HOOK-013 on_server_started：进程启动 ★（测试：`internal/hook/hook_test.go`、`internal/hook/golden_test.go`）
- [x] HOOK-014 on_shell_login：Shell 登录鉴权（测试：`conformance/shell_hook_test.go`、`internal/hook/shell_test.go`）
- [x] HOOK-015 on_stream_changed：流注册/注销 ★（测试：`conformance/rtmp_muxer_test.go`、`conformance/rtp_traffic_test.go`、`conformance/stream_changed_whip_test.go`、`conformance/rtmp_audio_policy_test.go`）
- [x] HOOK-016 on_stream_none_reader：流无人观看 ★（测试：`conformance/muxer_test.go`、`conformance/rtmp_traffic_test.go`）
- [x] HOOK-017 on_stream_not_found：播放流不存在 ★（测试：`conformance/rtmp_test.go`）
- [x] HOOK-018 hook.enable：Webhook 总开关（测试：`internal/hook/hook_test.go`）
- [x] HOOK-019 hook.timeoutSec：Webhook HTTP 超时(秒)（测试：`internal/hook/hook_test.go`）
- [x] HOOK-020 hook.alive_interval：on_server_keepalive 触发间隔（测试：`internal/hook/hook_test.go`）
- [x] HOOK-021 hook.stream_changed_schemas：on_stream_changed 协议过滤（测试：`conformance/rtmp_muxer_test.go`）
- [x] HOOK-022 hook.retry：Webhook 失败重试次数（测试：`internal/hook/hook_test.go`）
- [x] HOOK-023 hook.retry_delay：Webhook 重试间隔(秒)（测试：`internal/hook/hook_test.go`）

Go-ZLM 可选扩展：[通道累计流量统计](docs/traffic-stats.md)。新增 `on_traffic_stats` 和 `getTrafficStats`，无回调地址不创建计数器、不启动报告协程；回调失败有界保留累计，成功确认后清理未变化的闲置流，关闭及切换地址重置统计周期。已测试（`internal/app/traffic_process_test.go`、`internal/hook/traffic_test.go`、`internal/traffic/gate_test.go`），不计入原版兼容清单。

### PROTO 协议与服务

- [x] PROTO-001 RTSP 服务器 TCP 传输拉流/推流（测试：`conformance/rtsp_live_test.go`、`conformance/rtsp_timeout_test.go`、`conformance/rtsp_rtcp_test.go`、`internal/rtspserver/timeout_test.go`）
- [x] PROTO-002 RTSP 服务器 UDP 传输拉流/推流 ★（测试：`conformance/rtsp_live_test.go`、`conformance/rtsp_rtcp_test.go`、`internal/rtspserver/timeout_test.go`）
- [x] PROTO-003 RTSP 服务器 RTP 组播（测试：`conformance/multicast_test.go`、`conformance/relay_interop_test.go`、`internal/rtspserver/multicast_test.go`）
- [x] PROTO-004 RTSP 服务器 RTP over HTTP（测试：`conformance/rtsp_tunnel_test.go`、`internal/rtspserver/tunnel_test.go`）
- [x] PROTO-005 RTSP 服务器端推流（RTP over UDP/TCP），RTSP/RTSPS 直推 H.264 + AAC 转 RTMP、HTTP-FLV、HLS，支持 MP4 录制和断线续推（测试：`conformance/rtsp_live_test.go`、`conformance/rtsp_publish_test.go`、`internal/rtspserver/publish_test.go`、`conformance/rtp_ext_test.go`、`conformance/rtp_loss_test.go`、`conformance/rtp_packetize_test.go`、`conformance/relay_interop_test.go`、`conformance/rtsp_inband_test.go`、`conformance/rtsp_owner_test.go`、`conformance/rtsp_direct_toggle_test.go`）
- [ ] PROTO-006 RTSP 播放客户端，已验证 TCP 双轨 H.264/AAC、Basic、Digest 和取消，显式 UDP 成功与拒绝已有用例，网络中断后的回退和客户端组播接收待验证
- [ ] PROTO-007 RTSP 推流客户端，已验证 TCP 双轨 H.264/AAC、Basic、Digest 和断开，UDP 推流已通过同机回环，跨进程接收待复验
- [x] PROTO-008 RTSP Digest 鉴权（测试：`internal/rtsp/auth_test.go`、`conformance/rtsp_auth_test.go`、`conformance/rtsp_auth_replay_test.go`）
- [x] PROTO-009 RTSP Basic 鉴权（测试：`internal/rtsp/auth_test.go`、`conformance/rtsp_auth_test.go`、`conformance/rtsp_auth_replay_test.go`）
- [ ] PROTO-010 RTSP 异步可配置鉴权
- [x] PROTO-011 RTSP/RTSPS 直播输出 ★，支持 general.mergeWriteMS 合并发送和 rtsp.lowLatency（测试：`conformance/rtsp_live_test.go`、`conformance/rtsp_merge_write_test.go`、`conformance/rtsp_merge_udp_test.go`、`conformance/rtsp_merge_sources_test.go`、`conformance/rtsp_merge_rtcp_test.go`、`conformance/rtsp_merge_stall_test.go`、`conformance/rtsp_merge_replay_test.go`、`conformance/rtsp_merge_clients_test.go`、`internal/rtspserver/packet_cache_test.go`、`internal/rtspserver/bridge_test.go`、`internal/rtspserver/socket_flags_test.go`）
- [ ] PROTO-012 RTSP 拉流代理与静音音频
- [x] PROTO-013 RTMP 播放服务器，支持 general.mergeWriteMS 合并发送，GOP 缓存按批次计数，已有连接保留开播时的套接字设置（测试：`internal/rtmp/socket_flags_test.go`、`conformance/rtmp_test.go`、`internal/app/rtmp_process_test.go`、`conformance/rtmp_merge_write_test.go`、`conformance/rtmp_long_gop_test.go`、`internal/rtmpmedia/packet_cache_test.go`）
- [x] PROTO-014 RTMP 发布服务器（测试：`conformance/rtmp_test.go`、`conformance/rtmp_runtime_test.go`、`internal/app/rtmp_process_test.go`）
- [x] PROTO-015 RTMP 播放器客户端（测试：`conformance/rtmp_client_test.go`、`conformance/client_certificates_test.go`、`conformance/relay_interop_test.go`）
- [x] PROTO-016 RTMP 推流客户端（测试：`conformance/rtmp_client_test.go`、`conformance/client_certificates_test.go`、`conformance/relay_interop_test.go`）
- [x] PROTO-017 RTMP/RTMPS 直播输出 ★（测试：`conformance/rtmp_edge_test.go`、`conformance/rtmp_test.go`、`internal/app/rtmp_process_test.go`、`internal/app/rtmp_identity_test.go`）
- [x] PROTO-018 HTTP-FLV 直播服务 ★（测试：`conformance/flv_test.go`）
- [x] PROTO-019 HTTPS-FLV 直播服务（测试：`conformance/flv_test.go`）
- [x] PROTO-020 HTTP-FLV 播放器（测试：`conformance/flv_test.go`、`internal/flv/player_http_test.go`）
- [x] PROTO-021 WebSocket-FLV 直播 ★（测试：`conformance/flv_test.go`）
- [x] PROTO-022 WSS-FLV 直播（测试：`conformance/flv_test.go`）
- [x] PROTO-023 enhanced RTMP H265 推流与播放 ★（测试：`internal/rtmpmedia/replay_test.go`）
- [x] PROTO-024 enhanced RTMP AV1（测试：`conformance/rtmp_codecs_test.go`、`conformance/rtmp_codec_variants_test.go`）
- [x] PROTO-025 enhanced RTMP VP8/VP9（测试：`conformance/rtmp_codecs_test.go`、`conformance/rtmp_codec_variants_test.go`）
- [x] PROTO-026 enhanced RTMP OPUS（测试：`internal/rtmpmedia/replay_test.go`）
- [x] PROTO-027 HLS MPEG-TS 切片生成（测试：`internal/hls/tsmux_test.go`、`internal/hls/maker_test.go`、`conformance/hls_test.go`）
- [x] PROTO-028 HLS fMP4 切片生成 ★，支持 `hls.fmp4SegExt` 和同源 DASH 清单 `dash.mpd`（测试：`conformance/live_containers_test.go`、`conformance/dash_test.go`、`internal/hls/dash_test.go`、`internal/httpfile/dash_test.go`、`conformance/m5_test.go`）
- [x] PROTO-029 HLS Cookie 长连接与统计（测试：`internal/httpfile/hls_test.go`、`internal/hls/player_test.go`、`internal/httpcookie/cookie_test.go`、`conformance/hls_test.go`）
- [x] PROTO-030 HLS 播放器拉流转协议（测试：`conformance/protocol_convert_test.go`、`internal/hlsplayer/coverage_live_test.go`）
- [x] PROTO-031 HLS programDateTime 标签（测试：`internal/hls/maker_test.go`、`conformance/hls_test.go`）
- [x] PROTO-032 HTTP-TS 直播（测试：`conformance/live_containers_test.go`）
- [x] PROTO-033 HTTPS-TS 直播（测试：`conformance/live_containers_test.go`）
- [x] PROTO-034 WebSocket-TS 直播（测试：`conformance/live_containers_test.go`）
- [x] PROTO-035 WSS-TS 直播（测试：`conformance/live_containers_test.go`）
- [x] PROTO-036 HTTP-fMP4 直播（测试：`conformance/live_containers_test.go`）
- [x] PROTO-037 HTTPS-fMP4 直播（测试：`conformance/live_containers_test.go`）
- [x] PROTO-038 WebSocket-fMP4 直播（测试：`conformance/live_containers_test.go`）
- [x] PROTO-039 WSS-fMP4 直播（测试：`conformance/live_containers_test.go`）
- [x] PROTO-040 HTTP 目录索引（测试：`conformance/static_test.go`、`internal/httpfile/httpfile_test.go`）
- [x] PROTO-041 HTTP 文件下载与 Range 请求（测试：`conformance/static_test.go`、`internal/httpfile/httpfile_test.go`）
- [x] PROTO-042 HTTP 表单提交（测试：`internal/httpx/form_test.go`、`conformance/http_args_test.go`）
- [x] PROTO-043 HTTP Cookie 服务端（测试：`internal/httpcookie/cookie_test.go`、`conformance/static_test.go`）
- [x] PROTO-044 HTTP 跨域访问（测试：`conformance/static_test.go`、`internal/httpx/server_test.go`）
- [x] PROTO-045 HTTP 文件访问鉴权（测试：`conformance/static_test.go`、`internal/httpfile/httpfile_test.go`）
- [x] PROTO-046 WebSocket 服务器（测试：`internal/wsx/handshake_test.go`、`internal/wsx/frame_test.go`、`internal/wsx/conn_test.go`、`conformance/ws_test.go`）
- [x] PROTO-047 WebSocket 客户端（测试：`internal/wsclient/client_test.go`、`conformance/protocol_convert_test.go`）
- [x] PROTO-048 HTTP 客户端下载(断点续传)（测试：`internal/httpclient/download_test.go`）
- [x] PROTO-049 HTTP 客户端 API 请求器（测试：`internal/httpclient/requester_test.go`）
- [x] PROTO-050 HTTP 客户端文件上传（测试：`internal/httpclient/upload_test.go`）
- [x] PROTO-051 虚拟主机(域名隔离)（测试：`conformance/rtmp_domains_test.go`）
- [x] PROTO-052 按需转协议（RTSP、TS、fMP4 按读者状态独立回放，HLS 与 RTMP 按需封装）（测试：`conformance/demand_test.go`、`internal/ring/demand_test.go`、`internal/hls/recorder_test.go`、`internal/rtmpmedia/rtc_output_test.go`）
- [x] PROTO-053 RTMP/MP4/HLS 转 RTSP，RTMP 输入已验证 H.265 + AAC 双轨、PCMA 和 PCMU 单轨（测试：`conformance/rtsp_live_test.go`、`conformance/rtsp_codecs_test.go`、`conformance/mp4_vod_test.go`、`conformance/protocol_convert_test.go`）
- [x] PROTO-054 RTSP/MP4/HLS 转 RTMP（测试：`conformance/rtsp_publish_test.go`、`conformance/stream_proxy_live_test.go`、`conformance/mp4_vod_test.go`、`conformance/protocol_convert_test.go`）
- [x] PROTO-055 单流多轨道(多视频/多音频)，RTP/PS 按索引区分，HTTP-fMP4 保留双音轨，HTTP-FLV 只发首条音轨（测试：`conformance/rtp_multitrack_test.go`、`internal/media/indexed_test.go`、`internal/rtpsender/ps_sink_test.go`）
- [x] PROTO-056 先播后推（测试：`conformance/rtmp_delivery_test.go`）
- [x] PROTO-057 推流异常断开超时重连（测试：`conformance/rtmp_delivery_test.go`）
- [x] PROTO-058 秒开与低延时 GOP 缓存（测试：`conformance/rtmp_long_gop_test.go`）
- [x] PROTO-059 IPv6 监听与双栈（测试：`internal/netx/layout_test.go`、`internal/netx/listen_test.go`）
- [x] PROTO-060 播放器/推流器流量统计（测试：`conformance/rtmp_edge_test.go`、`conformance/rtmp_runtime_test.go`、`conformance/flow_report_test.go`）

### CODEC 编解码与封装

- [x] CODEC-001 H264 RTMP/FLV 封装 ★（测试：`internal/rtmpmedia/replay_test.go`）
- [x] CODEC-002 H264 RTP 打包 ★（测试：`internal/rtp`）
- [x] CODEC-003 H264 RTSP/fMP4/TS 轨道 ★（测试：`conformance/rtmp_shared_nal_test.go`、`conformance/live_containers_test.go`）
- [x] CODEC-004 H265 RTMP enhanced 封装 ★（测试：`internal/rtmpmedia/replay_test.go`）
- [x] CODEC-005 H265 RTP 打包 ★（测试：`internal/rtp`）
- [x] CODEC-006 H265 RTSP/fMP4/TS 轨道 ★（测试：`conformance/rtmp_delivery_test.go`、`conformance/rtmp_shared_nal_test.go`）
- [x] CODEC-007 AAC RTMP/FLV 封装 ★（测试：`internal/rtmpmedia/replay_test.go`）
- [x] CODEC-008 AAC RTP 打包 ★（测试：`internal/rtp`）
- [x] CODEC-009 AAC RTSP/fMP4/TS 轨道 ★（测试：`conformance/rtmp_delivery_test.go`、`conformance/live_containers_test.go`）
- [x] CODEC-010 G711A RTP 打包 ★（测试：`internal/rtp`）
- [x] CODEC-011 G711U RTP 打包 ★（测试：`internal/rtp`）
- [x] CODEC-012 Opus RTMP 封装（测试：`internal/rtmpmedia/replay_test.go`）
- [x] CODEC-013 Opus RTP 打包（测试：`conformance/rtp_ext_test.go`、`internal/rtp/ext_golden_test.go`）
- [x] CODEC-014 AV1 RTMP enhanced 封装（测试：`conformance/rtmp_codecs_test.go`、`conformance/rtmp_codec_variants_test.go`）
- [x] CODEC-015 AV1 RTP 打包（测试：`conformance/rtp_ext_test.go`、`internal/rtp/ext_golden_test.go`、`internal/rtp/av1_leb_test.go`、`conformance/rtp_ext_decode_test.go`）
- [x] CODEC-016 VP8 RTMP enhanced 封装（测试：`conformance/rtmp_codecs_test.go`、`conformance/rtmp_codec_variants_test.go`）
- [x] CODEC-017 VP8 RTP 打包（测试：`conformance/rtp_ext_test.go`、`internal/rtp/ext_golden_test.go`）
- [x] CODEC-018 VP9 RTMP enhanced 封装（测试：`conformance/rtmp_codecs_test.go`、`conformance/rtmp_codec_variants_test.go`）
- [x] CODEC-019 VP9 RTP 打包（测试：`conformance/rtp_ext_test.go`、`internal/rtp/ext_golden_test.go`）
- [x] CODEC-020 MP3 RTMP/FLV 封装（测试：`conformance/rtmp_codecs_test.go`、`conformance/rtmp_codec_variants_test.go`）
- [x] CODEC-021 MP3 RTP 打包（测试：`conformance/rtp_ext_test.go`、`internal/rtp/ext_golden_test.go`）
- [x] CODEC-022 JPEG RTP 打包（测试：`conformance/rtp_ext_test.go`、`internal/rtp/ext_golden_test.go`、`internal/rtp/jpeg_dht_test.go`、`conformance/rtp_ext_decode_test.go`）
- [x] CODEC-023 MP2 音频 RTP 打包（测试：`conformance/rtp_ext_test.go`、`internal/rtp/ext_golden_test.go`）
- [x] CODEC-024 L16 音频 RTP 打包（测试：`conformance/rtp_ext_test.go`、`internal/rtp/ext_golden_test.go`）
- [x] CODEC-025 仅转发不转协议的编码（测试：`internal/media/factory_test.go`）
- [x] CODEC-026 多编码间轨道 Factory 注册（测试：`internal/media/factory_test.go`）

### REC 录制与点播

- [x] REC-001 MP4 录制 ★，支持通过 `record.enableFmp4` 选择普通或分片 MP4，纯视频推流开启 `protocol.add_mute_audio` 时连续录像和事件录像带静音 AAC 音轨（[录制与播放边界](docs/record-matrix.md)）（测试：`conformance/mp4write_test.go`、`conformance/mp4write_ext_test.go`、`conformance/mp2v_bframes_test.go`、`conformance/record_matrix_test.go`、`conformance/record_mp4_test.go`、`conformance/record_rtmp_test.go`、`conformance/record_fmp4_test.go`、`conformance/record_mute_test.go`、`internal/record/recorder_test.go`、`internal/media/sink_test.go`、`conformance/m5_test.go`）
- [x] REC-002 MP4 录制 fastStart(moov 前置) ★（测试：`internal/record/mp4golden_test.go`、`internal/record/fmp4_test.go`）
- [x] REC-003 HLS TS 切片录制（测试：`internal/hls/recorder_test.go`、`internal/hls/files_test.go`、`conformance/hls_test.go`）
- [x] REC-004 HLS fMP4 切片录制 ★（测试：`conformance/live_containers_test.go`）
- [ ] REC-005 FLV 录制
- [x] REC-006 MP4 点播 seek（测试：`conformance/mp4_vod_test.go`、`internal/vod/player_test.go`）
- [x] REC-007 HTTP-FLV 点播 MP4（测试：`conformance/mp4_vod_test.go`、`conformance/mp4_demand_test.go`）
- [x] REC-008 WS-FLV 点播 MP4（测试：`conformance/mp4_vod_test.go`）
- [x] REC-009 RTSP 点播 MP4，支持 PLAY 跳转、倍速和 PAUSE 暂停后续播（测试：`conformance/mp4_vod_test.go`、`conformance/mp4_demand_test.go`、`conformance/rtsp_vod_test.go`）
- [x] REC-010 RTMP 点播 MP4（测试：`conformance/mp4_vod_test.go`、`conformance/mp4_demand_test.go`）
- [x] REC-011 on_record_mp4 回调负载 ★（测试：`conformance/record_mp4_test.go`、`internal/hook/record_test.go`）
- [x] REC-012 on_record_ts 切片通知（测试：`internal/hls/recorder_test.go`、`conformance/hls_test.go`）

### PROXY 拉流、推流代理与转发

- [x] PROXY-001 拉流代理 addStreamProxy ★，按 general.resetWhenRePlay 保留或重建转换输出，RTSP 上游按 rtsp.directProxy 直通原始 RTP（测试：`conformance/stream_proxy_test.go`、`conformance/stream_proxy_live_test.go`、`conformance/stream_proxy_replay_test.go`、`conformance/rtsp_proxy_direct_test.go`、`conformance/rtsp_proxy_direct_real_test.go`、`conformance/rtsp_client_transport_test.go`、`conformance/rtsp_proxy_udp_test.go`）
- [x] PROXY-002 删除拉流代理 delStreamProxy（测试：`conformance/stream_proxy_test.go`、`conformance/stream_proxy_live_test.go`）
- [x] PROXY-003 列出拉流代理 listStreamProxy，首次查询后开始统计 RTMP 和 RTSP TCP 拉流字节（测试：`conformance/stream_proxy_test.go`、`conformance/stream_proxy_live_test.go`）
- [x] PROXY-004 拉流代理详情 getProxyInfo，首次查询后开始统计 RTMP 和 RTSP TCP 拉流字节，RTSP 显式 UDP 在 PLAY 成功后可查零帧轨道（测试：`conformance/stream_proxy_test.go`、`conformance/stream_proxy_live_test.go`、`conformance/rtsp_proxy_udp_test.go`）
- [x] PROXY-005 推流代理 addStreamPusherProxy（测试：`conformance/pusher_proxy_test.go`、`conformance/pusher_peer_test.go`）
- [x] PROXY-006 删除推流代理 delStreamPusherProxy（测试：`conformance/pusher_proxy_test.go`、`conformance/pusher_peer_test.go`）
- [x] PROXY-007 列出推流代理 listStreamPusherProxy（测试：`conformance/pusher_proxy_test.go`、`conformance/pusher_peer_test.go`）
- [x] PROXY-008 推流代理详情 getProxyPusherInfo（测试：`conformance/pusher_proxy_test.go`、`conformance/pusher_peer_test.go`）
- [ ] PROXY-009 PlayerProxy 先播后推
- [x] PROXY-010 FFmpeg 拉流 addFFmpegSource（测试：`conformance/record_segment_test.go`、`conformance/ffmpeg_source_test.go`、`internal/webapi/ffmpeg_api_test.go`、`internal/ffmpeg/concurrent_test.go`）
- [x] PROXY-011 删除 FFmpeg 源 delFFmpegSource（测试：`conformance/ffmpeg_source_test.go`、`internal/webapi/ffmpeg_api_test.go`、`internal/ffmpeg/concurrent_test.go`）
- [x] PROXY-012 列出 FFmpeg 源 listFFmpegSource（测试：`conformance/ffmpeg_source_test.go`、`internal/webapi/ffmpeg_api_test.go`、`internal/ffmpeg/concurrent_test.go`）
- [ ] PROXY-013 FFmpeg 拉流任意容器/协议
- [x] PROXY-014 FFmpeg 实时截图 getSnap ★（测试：`conformance/snap_test.go`、`internal/snap/snap_test.go`）
- [x] PROXY-015 默认截图占位图 api.defaultSnap(www/logo.png 47255 字节) ★（测试：`conformance/snap_test.go`、`internal/webapi/snap_api_test.go`）

### RTP 与 GB28181

- [x] RTP-001 GB28181 UDP RTP 收流 ★（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-002 GB28181 TCP 被动 RTP 收流 ★（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-003 GB28181 TCP 主动 RTP 收流（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-004 RTP PS 流解复用 ★（测试：`internal/mpegps/oracle_test.go`、`internal/mpegps/unit_test.go`；TS 封装 `internal/mpegts/mpegts_test.go`）
- [x] RTP-005 RTP TS/ES 推流接入（测试：`internal/rtpserver/process_test.go`）
- [x] RTP-006 RTP ehome 推流（测试：`internal/rtpserver/splitter_test.go`）
- [x] RTP-007 RTP 收流 SSRC 过滤 ★（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-008 RTP 转 RTSP/RTMP/HLS/FLV ★（测试：`conformance/rtp_play_test.go`、`internal/rtpserver/playback_test.go`、`conformance/rtp_gb_hevc_play_test.go`、`conformance/hevc_playback_test.go`、`conformance/m5_test.go`）
- [x] RTP-009 openRtpServer 收流端口 ★（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-010 closeRtpServer 关闭收流 ★（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-011 openRtpServerMultiplex 端口复用（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-012 listRtpServer 列表（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-013 connectRtpServer 连远端（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-014 startSendRtp 主动发送（支持 from_mp4 按需加载本地录像）（测试：`conformance/rtp_sender_vod_test.go`、`conformance/rtp_sender_media_test.go`、`conformance/rtp_sender_test.go`、`conformance/rtp_sender_rtcp_test.go`、`conformance/rtp_sender_limit_test.go`、`conformance/rtp_sender_stability_test.go`）
- [x] RTP-015 startSendRtpPassive 被动发送（支持 from_mp4 按需加载本地录像）（测试：`conformance/rtp_sender_vod_test.go`、`conformance/rtp_sender_media_test.go`、`conformance/rtp_sender_test.go`）
- [x] RTP-016 startSendRtpTalk 语音对讲（支持 from_mp4 按需加载本地录像）（测试：`conformance/rtp_sender_vod_test.go`、`conformance/rtp_sender_media_test.go`、`conformance/rtp_sender_test.go`、`conformance/rtp_sender_talk_close_test.go`）
- [x] RTP-017 stopSendRtp 停止发送（测试：`conformance/rtp_sender_test.go`、`internal/rtpsender/muxctrl_integration_test.go`、`conformance/rtp_sender_stability_test.go`）
- [x] RTP-018 listRtpSender 列表（测试：`conformance/rtp_sender_test.go`、`internal/rtpsender/muxctrl_integration_test.go`）
- [x] RTP-019 getRtpInfo 查询（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-020 updateRtpServerSSRC 更新 SSRC（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-021 pauseRtpCheck/resumeRtpCheck（测试：`internal/rtpserver/server_test.go`、`conformance/rtp_server_test.go`）
- [x] RTP-022 RTP 组播发送（测试：`conformance/multicast_test.go`、`conformance/relay_interop_test.go`、`internal/rtspserver/multicast_test.go`）
- [x] RTP-023 双向语音对讲（测试：`conformance/rtp_sender_media_test.go`、`conformance/rtp_sender_return_test.go`、`conformance/rtp_sender_talk_close_test.go`）

### RTC WebRTC

- [x] RTC-001 WebRTC 播放(HTTP API webrtc) ★，支持 rtc.bfilter 过滤 H.264 B 帧。Chrome 实测可解 VP8、VP9、AV1，RTMP 的 H264 和 AAC 组合只能播放视频。低延迟下，同一 RTMP 消息的多切片 H.264 经 RTSP 代理预览可完整显示，固定官方版在 Chrome 下只显示第一片；RTSP 入站明确标记尚有切片时，即使间隔超过静默窗口，也不提前结束画面（测试：`conformance/webrtc_delayed_slices_test.go`、`internal/webrtc/h264_delayed_slice_test.go`、`internal/rtp/h264_boundary_test.go`、`conformance/webrtc_preview_slices_test.go`、`internal/webrtc/h264_slices_test.go`、`conformance/webrtc_browser_test.go`、`conformance/webrtc_media_test.go`、`conformance/webrtc_bfilter_test.go`、`internal/webrtc/bfilter_test.go`）
- [x] RTC-002 WebRTC 推流，支持 H264、H265、VP8、VP9、AV1、Opus、PCMA、PCMU（测试：`conformance/whip_test.go`、`conformance/webrtc_codecs_test.go`）
- [x] RTC-003 WHIP 推流端点，同名 RTMP 拉流解码 H264，同名 RTSP 播放 H264 和 Opus，支持按需首播和复接，关闭 rtsp.directProxy 后由复用器生成 RTSP 描述（测试：`conformance/whip_test.go`、`conformance/whip_rtsp_test.go`、`conformance/whip_rtsp_pion_test.go`、`conformance/whip_rtsp_cache_test.go`、`conformance/whip_rtsp_remux_test.go`、`conformance/whip_rtsp_raw_test.go`、`conformance/whip_rtsp_order_test.go`、`conformance/whip_burst_test.go`）
- [x] RTC-004 WHEP 播放端点，支持 WHIP 同名重连、丢包后恢复关键帧与 Opus 音频（测试：`conformance/webrtc_network_test.go`、`conformance/whip_test.go`）
- [x] RTC-005 ICE UDP 连通 ★（测试：`conformance/webrtc_media_test.go`）
- [x] RTC-006 ICE TCP 模式（测试：`conformance/webrtc_advanced_test.go`）
- [x] RTC-007 DTLS-SRTP 加解密 ★（测试：`conformance/webrtc_media_test.go`）
- [x] RTC-008 NACK/RTX 丢包重传（测试：`conformance/webrtc_network_test.go`、`conformance/webrtc_feedback_test.go`、`internal/webrtc/cc_test.go`）
- [ ] RTC-009 TWCC 拥塞控制。WHIP 上行已验证反馈和 Chrome 带宽估计变化。固定码率源的 WHEP 下行在限速、丢包后能恢复播放，未观察到服务按反馈降低原发速率
- [x] RTC-010 REMB/PLI/SR/RR RTCP（测试：`internal/webrtc/cc_test.go`、`conformance/webrtc_args_test.go`）
- [x] RTC-011 DataChannel（测试：`conformance/webrtc_browser_room_test.go`、`conformance/webrtc_room_test.go`）
- [x] RTC-012 WebRTC 房间与 broadcastMessage（测试：`conformance/webrtc_browser_room_test.go`、`conformance/webrtc_room_test.go`）
- [x] RTC-013 WebrtcRoomKeeper 保活（测试：`conformance/webrtc_room_test.go`、`conformance/webrtc_disconnect_test.go`）
- [x] RTC-014 Simulcast 推流（测试：`conformance/webrtc_simulcast_test.go`）
- [ ] RTC-015 WebRTC GOP 缓冲秒开 ★
- [x] RTC-016 ICE-full 客户端拉流/推流/P2P（测试：`conformance/webrtc_advanced_test.go`、`conformance/webrtc_codecs_test.go`、`conformance/webrtc_p2p_test.go`、`internal/webrtc/p2p_test.go`、`conformance/webrtc_p2p_policy_test.go`、`internal/webrtc/p2p_policy_test.go`、`conformance/webrtc_proxy_pending_test.go`）
- [ ] RTC-017 TURN 穿透(与官方行为一致)
- [ ] RTC-018 WebRTC 单端口多线程
- [x] RTC-019 delete_webrtc 清理会话（测试：`conformance/webrtc_disconnect_test.go`、`conformance/whip_test.go`）
- [x] RTC-020 listWebrtcRooms/listWebrtcRoomKeepers（测试：`conformance/webrtc_room_test.go`、`conformance/webrtc_p2p_test.go`）

### SYS 系统能力

- [x] SYS-001 日志切片与 log-dir/log-size/log-slice（测试：`internal/logx/logx_test.go`、`internal/logx/rolling_test.go`）
- [x] SYS-002 Daemon 守护进程模式（测试：`internal/app/process_test.go`）
- [ ] SYS-003 CPU 亲和性 --affinity
- [x] SYS-004 getThreadsLoad 线程负载（测试：`conformance/apidiff_inproc_test.go`）
- [x] SYS-005 getWorkThreadsLoad 工作线程负载（测试：`conformance/apidiff_inproc_test.go`）
- [x] SYS-006 getStatistic 统计接口（测试：`conformance/apidiff_inproc_test.go`、`conformance/statistic_test.go`）
- [x] SYS-007 SSL 证书热加载(-s/default.pem)（测试：`internal/tlsconf/golden_test.go`、`internal/tlsconf/store_test.go`、`internal/tlsconf/parse_test.go`）
- [x] SYS-008 api.secret HTTP API 鉴权（测试：`conformance/apidiff_inproc_test.go`、`internal/webapi/webapi_test.go`）
- [x] SYS-009 restartServer 平滑重启 ★（测试：`internal/app/process_test.go`）
- [x] SYS-010 version 命令行与 API（测试：`conformance/cli_test.go`）
- [x] SYS-011 config.ini 热加载与保存（测试：`internal/app/process_test.go`）
- [x] SYS-012 http.allow_ip_range 访问控制（HTTP 接口与文件访问）（测试：`conformance/static_test.go`、`conformance/api_ip_test.go`、`internal/httpx/ip_test.go`、`internal/webapi/webapi_test.go`）
- [ ] SYS-013 cluster 溯源回源
- [x] SYS-014 multicast 组播 RTP（测试：`conformance/multicast_test.go`、`conformance/relay_interop_test.go`、`internal/rtspserver/multicast_test.go`）
- [x] SYS-015 Shell Telnet 调试服务（测试：`conformance/shell_test.go`、`internal/shell/session_test.go`、`internal/shell/commands_test.go`、`internal/shell/options_test.go`）
- [x] SYS-016 无人观看自动关流策略（测试：`conformance/muxer_test.go`）
- [x] SYS-017 NoticeCenter 内部事件总线（测试：`internal/events/bus_test.go`）
- [x] SYS-018 EventPoller 线程池与任务队列（负载统计分组，不实现线程池类）（测试：`internal/loadgroup/loadgroup_test.go`、`internal/netx/groups_test.go`）
- [x] SYS-019 MediaServer 命令行入口 cmd/MediaServer（测试：`internal/app/process_test.go`）
- [x] SYS-020 对照测试台 conformance 框架（测试：`conformance/`、`conformance/harness/`）

### TEST 上游自带测试

- [x] TEST-001 门禁用例 test_av1_rtmp（测试：`internal/rtmpmedia/av1_gate_test.go`）
- [x] TEST-002 门禁用例 test_amf（测试：`internal/rtmp/amf_gate_test.go`、`conformance/scenarios/rtmp_amf.go`）
- [x] TEST-003 门禁用例 test_hls_cookie_data（测试：`internal/hls/player_test.go`）
- [x] TEST-004 门禁用例 test_http_cookie_path_bounds（测试：`internal/httpfile/httpfile_test.go`）
- [x] TEST-005 门禁用例 test_media_source_tracks（测试：`internal/media/muxer_test.go`）
- [x] TEST-006 门禁用例 test_rtcp_xr_bounds（测试：`internal/rtp/rtcp_oracle_test.go`）
- [x] TEST-007 门禁用例 test_rtmp_audio_bounds（测试：`internal/rtmpmedia/audio_bounds_test.go`）
- [x] TEST-008 门禁用例 test_rtp_session_bounds（测试：`internal/rtpserver/splitter_test.go`）
- [x] TEST-009 门禁用例 test_sortor（测试：`internal/rtp/oracle_test.go`、`internal/rtp/sortor_test.go`）
- [x] TEST-010 门禁用例 test_stun_attribute_bounds（测试：`internal/webrtc/stun_bounds_test.go`）
- [x] TEST-011 门禁用例 test_webrtc_regression（测试：`conformance/webrtc_regression_test.go`、`conformance/webrtc_location_test.go`）
- [x] TEST-012 集成脚本 tests/integration/test_av1_rtmp_startup.py（测试：`tests/integration/test_av1_rtmp_startup.py`、`internal/app/upstream_script_test.go`）
- [x] TEST-013 集成脚本 tests/integration/rtmp_setdataframe.py（测试：`tests/integration/rtmp_setdataframe.py`、`internal/rtmp/session_test.go`）
- [x] TEST-014 集成脚本 tests/integration/av1_rtmp_metadata.py（测试：`tests/integration/av1_rtmp_metadata.py`）


## 不做的功能

以下能力永久不实现，**不进入**上方功能清单。

### SRT

- 协议：SRT 推流/播放/UDP 服务（`main.cpp` 中 `ENABLE_SRT` 相关逻辑）。
- 配置：`config.ini` 的 `[srt]` 章节（`timeoutSec`、`port`、`latencyMul`、`pktBufSize`、`passphrase`）。
- 说明：`addFFmpegSource` 在上游可拉取 `srt://` 地址，Go 版不提供 SRT 监听与 SRT 协议栈；若需拉取 SRT 源，不在本项目范围内。

### ONVIF

- HTTP API：`/index/api/searchOnvifDevice`、`/index/api/getStreamUrl`（依赖 `Onvif/` 与 SOAP）。
- 配置：`config.ini` 的 `[onvif]` 章节（`port`）。

## 范围说明

下列内容存在于上游仓库或配置中，但**不属于**官方 MediaServer 进程对外运行行为。用户已确认下列内容全部不做，不进入功能清单。

表中的目录和内容都指上游仓库；本仓库自己的 `tools/builder`、`tools/probes`、`tools/mediadiff`（测试用工具）不在此列。

| 范围 | 说明 | 状态 |
|------|------|------|
| C API (`api/`) | 嵌入式 SDK 接口 | 不做（用户已确认） |
| 语言绑定 (`golang/` 等) | 非 MediaServer 本体 | 不做（用户已确认） |
| Python 插件 | `ENABLE_PYTHON` 编译开关（官方镜像未启用）、`server/pyinvoker.*`、`python.plugin` 配置键（只在启用时注册，默认 `config.ini` 没有 `[python]` 章节）、pybind11 | 不做（用户已确认） |
| Android/iOS 工程 | 移动端示例与打包 | 不做（用户已确认） |
| `player/` | 独立播放器程序 | 不做（用户已确认） |
| `package/`、`docker/`、`k8s/` | 打包与部署脚本 | 不做（用户已确认） |
| `tools/`、`postman/` | 辅助工具与接口集合 | 不做（用户已确认） |

另外，官方版没有 `http.forbid_ip_range` 这个配置项（上游源码和官方版实测数据包里都没有），`http.allow_ip_range` 作用于 HTTP 接口和 HTTP 文件访问，RTSP、RTMP 不读它，所以功能清单里不列禁止 IP 段。

## 测试素材

扩展编码回归用 `TestRTPExtPlayback` 解码从 RTSP 实收的 JPEG 和 AV1，检查畸形包和丢片后的恢复。`TestRTPSenderSustained` 同时收取 TCP 和 UDP 两路 PCMA，持续 33 秒后并发停发并重新接入。

`TestRTMPCodecVariants` 核对 RTMP 播放端收到的每帧载荷，再用 ffprobe 解码。`TestRTMPVariantTracks` 检查关闭静音补轨后，纯视频首播是否多出音频声明和配置包。原生 ffprobe 9.0.2 直拉这组样片时，两端都能识别 AV1 和 VP9，VP8 显示为 unknown。48 kHz 立体声 MP3 重封装后，官方和 Go 版都返回 `0x00` 音频头，直拉时被识别为 5512 Hz 单声道 PCM。后两种只确认了净载荷可以解码。

`testdata/media/ext-*` 中的八份基础素材是用固定官方镜像中的 ffmpeg 合成的测试图和 440 Hz 正弦波。重制时请指定 `--platform=linux/amd64`，使用 `conformance/harness/constants.go` 中的 `oracleImageAMD64`。进入镜像后在空目录运行下列命令，生成的八份素材均小于 200 KB。Ogg 的流序号由编码器随机生成，页校验值也随之变化，比较时只取音频帧。

```sh
set -e
for c in libaom-av1 libvpx libvpx-vp9; do
  ffmpeg -loglevel error -f lavfi -i testsrc2=s=96x64:r=25 -frames:v 1 -threads 1 -c:v "$c" -f ivf "ext-$c.ivf"
done
ffmpeg -loglevel error -f lavfi -i testsrc2=s=96x64:r=25 -frames:v 1 -threads 1 -c:v mjpeg -huffman default -pix_fmt yuvj420p -f mjpeg ext-jpeg.jpg
for c in libmp3lame mp2 libopus pcm_s16be; do
  case "$c" in
    libmp3lame) fmt='-write_xing 0 -id3v2_version 0 -f mp3';;
    mp2) fmt='-f mp2';;
    libopus) fmt='-f opus';;
    pcm_s16be) fmt='-f s16be';;
  esac
  ffmpeg -loglevel error -f lavfi -i sine=f=440:r=48000 -frames:a 4 -ac 2 -c:a "$c" -b:a 128k $fmt "ext-$c.audio"
done
```

另有一张双量化表图片 `ext-jpeg-restart.jpg`，由 `ext-jpeg.jpg` 生成。每四个 MCU 插入一个重启标记，包含 RST0 到 RST4。以下命令在素材目录执行，测试直接使用已入库的样片。

```sh
ffmpeg -v error -i ext-jpeg.jpg -frames:v 1 -f image2pipe -vcodec ppm - | cjpeg -quality 80 -sample 2x2 -restart 4B > ext-jpeg-restart.jpg
```

`ZLM_TARGET=oracle ZLM_RECORD=1 go test ./conformance -run '^TestRTPExtGolden$' -count=1` 关闭 RTSP 直通，用 TCP 交织推送首帧及异常包，抓取重封装后的 RTP。重录三次需核对全部 45 个 JSON 的摘要，含 AV1 内外层长度和跨包恢复、VP9 高层号、截断恢复及 JPEG 零宽高。去掉 `ZLM_RECORD` 对官方版复验，换成 `ZLM_TARGET=go` 则在 Go 编解码器上重放相同输入。Go 版 RTSP 进程的推拉由 ZLM-31 负责。`go test ./internal/rtp -run TestRTPExtConcurrent -count=1` 另用官方输出包校验还原的帧。网络解包会先过滤异常长度，用[AV1 原始帧探针](docs/probes.md#av1-原始帧打包)独立验证打包器。RTP/JPEG 不传输霍夫曼表，拆表、段前填充及零间隔重启标记用[官方编码器探针](docs/probes.md#jpeg-原图编码)单独校验。
