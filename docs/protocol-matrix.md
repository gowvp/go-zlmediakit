# 协议互转矩阵对照文档

本文档汇总流媒体推流协议 × 播放协议 × 编码格式的逐格测试对照结果。

## 1. 矩阵总表与验证依据

| 推流协议 | 播放协议 | 编码组合 | 官方版支持 | Go 版现状 | 验证用例与金样路径 |
|---|---|---|---|---|---|
| RTSP | RTSP | H264+AAC | 支持 | 支持 | `conformance/matrix_test.go` 实测推流 + DESCRIBE，金样：`testdata/golden/conformance/TestProtocolMatrix.json` |
| RTSP | HLS-TS | H264+AAC | 支持 | 支持 | `conformance/matrix_test.go` 实测推流 + HLS 端点探测 |
| RTP (GB28181) | RTSP | H264+Opus | 支持 | 支持 | `conformance/matrix_test.go` 真实 UDP 推入 PS 报文 + getRtpInfo 在线验证 (评论3573专项) |
| RTMP | HLS-TS | G711A | 支持（0x90 轨） | 支持 | `conformance/matrix_test.go` 对齐官方 0x90 轨行为 |
| RTMP | RTMP | H264+AAC | 支持 | 支持 | `conformance/scenarios/rtmp_bridge.go` |
| RTMP | HTTP-FLV | H264+AAC | 支持 | 支持 | `conformance/media_players_sessions_test.go` |
| RTMP | WS-FLV | H264+AAC | 支持 | 支持 | `conformance/protocol_convert_test.go` |
| RTMP | RTSP | H264+AAC | 支持 | 支持 | `conformance/scenarios/rtmp_bridge.go` |
| RTMP | HLS-TS | H264+AAC | 支持 | 支持 | `conformance/record_task_test.go` |
| RTMP | HLS-fMP4 | H265+AAC | 支持 | 支持 | `conformance/record_fmp4_test.go` |
| RTMP | WebRTC | H264+Opus | 支持 | 支持 | `conformance/whip_rtsp_test.go` |
| RTSP | RTMP | H264+AAC | 支持 | 支持 | `conformance/rtsp_publish_test.go` |
| RTSP | HTTP-FLV | H264+AAC | 支持 | 支持 | `conformance/rtsp_publish_test.go` |
| RTSP | RTSP | H265+AAC | 支持 | 支持 | `conformance/whip_rtsp_remux_test.go` |
| RTSP | WebRTC | H264+Opus | 支持 | 支持 | `conformance/webrtc_media_test.go` |
| RTP (GB28181) | RTMP | H264+AAC | 支持 | 支持 | `conformance/rtp_server_test.go` |
| RTP (GB28181) | HTTP-FLV | H264+AAC | 支持 | 支持 | `conformance/rtp_server_test.go` |
| RTP (GB28181) | HLS-TS | H264+AAC | 支持 | 支持 | `conformance/rtp_server_test.go` |
| WebRTC | WebRTC | H264+Opus | 支持 | 支持 | `conformance/webrtc_room_test.go` |
| WebRTC | HTTP-FLV | H264+Opus | 支持 | 支持 | `conformance/whip_test.go` |

## 2. 自动化执行入口与双端金样

自动化矩阵测试入口位于 `conformance/matrix_test.go`。测试全面采用实际建立推流连接（如 RTSP ANNOUNCE/SETUP/RECORD、RTP UDP openRtpServer）、发送真实视频关键帧与音频报文、发起真实播放拉流（RTSP DESCRIBE、HLS 探测）并断言媒体信息，接入标准 harness.Case 金样机制，杜绝纯状态码空转。

- 官方镜像录制命令：`ZLM_TARGET=oracle ZLM_RECORD=1 go test -count=1 -v ./conformance -run TestProtocolMatrix`（实测连录 3 次，耗时分别为 22.77s、22.30s、23.16s，结果 100% 一致）。
- Go 版对照比对命令：`ZLM_TARGET=go go test -count=1 -v ./conformance -run TestProtocolMatrix`（实测耗时 16.46s，100% PASS）。
- 变异测试证据：故意修改 `has_video` 断言期望，用例当场红灯报错退出（`与金样不一致: 期望 true, 实际 false`，exit 1），还原后全绿，变异成功杀死。
