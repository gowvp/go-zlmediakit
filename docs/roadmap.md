# go-zlm 里程碑路线图

里程碑按功能纵切片推进：每个功能从黑盒测试做到 Go 实现，不预先搭 C++ 基础设施的 Go 副本（见 `docs/architecture.md` 的 ADR-016）。

顺序依据：**owl 当前依赖（清单中带 ★ 的项）优先**，在 M7 完成可替换 owl 现用 C++ ZLM 的检查点；其余能力在 M8 补齐。永久不包含 SRT、ONVIF（见 CHANGELOG「不做的功能」），也不包含 CHANGELOG「范围说明」列出的非 MediaServer 本体内容。

| 里程碑 | 目标摘要 | 清单编号（M0–M6、M8 每个编号只出现一次） |
|--------|----------|------------------------------------------|
| **M0** 基础设施 | 命令行与 `cmd/MediaServer` 入口、配置加载与保存、日志（slog）、HTTP 服务（静态文件、Cookie、WebSocket 服务端）、API 框架与系统类接口、JSON 输出格式（jsoncpp 风格）、Hook 框架（keepalive、on_server_started、on_server_exited 等）、对照测试台、探针工具、CHANGELOG 校验测试 | CLI-001–012；CFG-001、CFG-006、CFG-007、CFG-017–020、CFG-025、CFG-031、CFG-033；API-001、API-019、API-020、API-022、API-030、API-032、API-033、API-035、API-048、API-049、API-054、API-059、API-069；HOOK-002、HOOK-011–013、HOOK-018–020、HOOK-022、HOOK-023；PROTO-040–046、PROTO-059；SYS-001–012、SYS-017–020；TEST-004 |
| **M1** 媒体核心 | MediaSource、MultiMediaSourceMuxer、Track、Frame、时间戳、事件、Factory；播放与推流鉴权、流注册与注销、无人观看、流不存在等 Hook；媒体查询与关流类 API | CFG-004、CFG-009、CFG-021–024、CFG-026–028；API-003、API-008、API-009、API-021、API-023–025、API-036、API-038、API-039；HOOK-001、HOOK-003、HOOK-004、HOOK-015–017、HOOK-021；PROTO-051、PROTO-052、PROTO-055–058、PROTO-060；CODEC-003、CODEC-006、CODEC-009、CODEC-025、CODEC-026；SYS-016；TEST-005 |
| **M2** RTMP 与 FLV | AMF、RTMP 服务端与客户端（含 enhanced RTMP）、FLV 封装、HTTP-FLV、WebSocket-FLV | CFG-012；PROTO-013–026、PROTO-054；CODEC-001、CODEC-004、CODEC-007、CODEC-012、CODEC-014、CODEC-016、CODEC-018、CODEC-020；TEST-001、TEST-002、TEST-007、TEST-012–014 |
| **M3** RTP 与 GB28181 | RtpServer、RtpProcess、PS 解复用（含 MPEG_H26X_VERIFY、MPEG_ZERO_PAYLOAD_LENGTH、MPEG_DAHUA_AAC_FROM_G711 三个兼容行为）、UDP 与 TCP 收流、RTP 发送、openRtpServer 系列接口 | CFG-013、CFG-014、CFG-034、CFG-035；API-010、API-011、API-029、API-041、API-042、API-050–052、API-055、API-063–065、API-067、API-068；HOOK-007、HOOK-010；RTP-001–021、RTP-023；TEST-008、TEST-009 |
| **M4** RTSP 与拉流代理 | RTSP 服务端与客户端、SDP、鉴权、RTP 打包与解包、拉流代理（addStreamProxy 与播放器代理）、拉流代理的暂停、跳转与倍速接口 | CFG-015；API-004、API-016、API-027、API-043、API-053、API-057、API-060；HOOK-008、HOOK-009；PROTO-001–012、PROTO-053；CODEC-002、CODEC-005、CODEC-008、CODEC-010、CODEC-011、CODEC-013、CODEC-015、CODEC-017、CODEC-019、CODEC-021–024；PROXY-001–004、PROXY-009；TEST-006 |
| **M5** HLS、录制与截图 | HLS（TS 与 fMP4）、HTTP-TS 与 HTTP-fMP4 直播、MP4 录制与点播、startRecord、stopRecord、getSnap、on_record_mp4 | CFG-003、CFG-005、CFG-010、CFG-029、CFG-030；API-013、API-014、API-026、API-031、API-037、API-047、API-056、API-058、API-061、API-062、API-066；HOOK-005、HOOK-006；PROTO-027–029、PROTO-031–039；REC-001–012；PROXY-014、PROXY-015；TEST-003 |
| **M6** WebRTC | `/index/api/webrtc`、WHIP、WHEP、ICE、DTLS-SRTP、NACK、DataChannel、TURN、房间（优先用 pion 等 Go 库，用测试证明与官方版一致） | CFG-011、CFG-036、CFG-037；API-006、API-007、API-012、API-018、API-034、API-045、API-046、API-070–072；RTC-001–020；TEST-010、TEST-011 |
| **M7** owl 联调收口 | owl 的 12 个接口、9 个 Hook 与全部 ★ 项的端到端对照测试，按 owl 的 `Setup()` 实际下发的配置与调用顺序验证（只读参考 owl 仓库，不修改）；完成即达到「可替换 owl 现用 C++ ZLM」的检查点 | API-004、API-009、API-010、API-024、API-030、API-031、API-050、API-054、API-059、API-061、API-066、API-070；HOOK-003–005、HOOK-007、HOOK-012、HOOK-013、HOOK-015–017（共 12 个接口与 9 个 Hook，编号已列在各自所属里程碑，此处只做联调验收） |
| **M8** 其余功能 | 其余接口与 Hook、FFmpegSource、推流代理、集群回源、组播、Shell、HLS 播放器、HTTP 与 WebSocket 客户端等，直至清单（除 SRT、ONVIF）全部勾选 | CFG-002、CFG-008、CFG-016；API-002、API-005、API-015、API-017、API-028、API-040、API-044；HOOK-014；PROTO-030、PROTO-047–050；PROXY-005–008、PROXY-010–013；RTP-022；SYS-013–015 |

## 当前进度

按 CHANGELOG 功能清单实时统计（统计日期 2026-12-27：已勾 317 / 333）。M7 是验收行，不独占编号，不重复计入总数；CHANGELOG 中带 ★ 的项为 58 / 59，供 M7 联调参考。

| 里程碑 | 已勾 / 总数 |
|--------|-------------|
| M0 | 68 / 69 |
| M1 | 39 / 40 |
| M2 | 30 / 30 |
| M3 | 44 / 44 |
| M4 | 36 / 42 |
| M5 | 43 / 45 |
| M6 | 31 / 35 |
| M8 | 26 / 28 |
| 合计 | 317 / 333 |

M5 的 12 项 ★ 都有测试路径。还剩两个未勾的编号。CFG-030 写的 `record.filePath` 不在官方默认配置里，实际路径由 `protocol.mp4_save_path` 或 `startRecord` 的 `customized_path` 指定。REC-005 的 FLV 录像只找到 C API 和测试程序入口，官方 MediaServer 的 `startRecord` 只接受 0 到 4，传 5 会失败。这两项保留原编号和未勾选状态。[录制与播放边界](record-matrix.md)列出官方接口的返回值和 24 个录制样本的测试入口。

[M5 联调测试](../conformance/m5_test.go)用同一段国标流检查四路播放的连续画面，再用代理流检查录像、截图、HLS-fMP4、删除权限和跨流隔离。两种官方镜像的 `Server` 头包含不同的编译时间，分别录制金样。Go 版使用默认的 amd64 金样。

## 归属规则

- CHANGELOG 功能清单共 333 项；每个编号恰好归属 M0–M6、M8 中的一个里程碑。M7 不独占编号，它是对全部 ★ 项的联调验收。
- 同一功能在不同分类里各有一项时（例如 API-050 与 RTP-009 都是 openRtpServer），随实现它的模块一起完成，分别勾选。
- TEST 项随被测模块所在里程碑一起完成：先在 Go 里写出等价测试，通过后再勾选。
- 编号归属只表示计划顺序；实施中如发现依赖关系需要调整，先改本文件再改计划，保持「每个编号只出现一次」。

## M0 详细说明

M0 原有 70 项。官方版没有 `http.forbid_ip_range`，因此移除了 CFG-032，现有 69 项。Go 版能解析 `--affinity`（CLI-008），但不会把线程绑定到 CPU 核心，SYS-003 仍未勾选。详见 [功能清单](../CHANGELOG.md)和[已知差异](deviations.md)。

实现与官方版一致的配置加载：`config.ini` 共 **184** 个键（含 `api.secret`）；`getServerConfig` 返回 **183** 个键（不含 `api.secret`）。启动时若 `api.secret` 为默认值则替换为随机 32 位字符串并写回配置文件（CFG-017、CFG-018）。

## M4 验收范围

当前进度按功能清单的勾选统计。RTSP 配置、播放客户端、推流客户端、异步鉴权、代理补音和先播后推还要逐项验收。显式请求 UDP 时，对端只支持 TCP 会返回 461，见 `TestRTSPProxyTransport`。服务端组播发包和客户端组播接收要分别验证。

- [直推转协议](../conformance/rtsp_publish_test.go)用 RTSP 和 RTSPS 推流，分别解码 RTMP、HTTP-FLV、RTSP 和 HLS，再检查录制和注销。转 RTMP 的编号计入 M2。
- [摄像头代理](../conformance/m4_proxy_test.go)分别使用本机源和独立官方摄像头，核对来源、三端双轨解码、关闭、重复关闭和同名复接。[补音和先播后推](../conformance/m4_proxy_edge_test.go)另验纯视频源的静音开关，以及先发起播放再创建代理时原连接能否收到媒体。
- 单路播放、20 路代理各带 5 个 RTSP 读者、官方双架构对照分别记录。单路通过不能证明并发容量。

### M4 关流实测与待验项

摄像头代理用 `POST /index/api/close_streams` 关闭同一条流的全部输出。请求带 `secret`、`app`、`stream` 和 `force=true`，省略 `schema`。关闭前确认 RTSP、RTMP 和 HLS-fMP4 已登记。测试要求首次命中并关闭 3 项，媒体和代理注销后再次关闭命中 0 项，同名重建后仍能播放。

- Go 和官方 arm64 在本机源、独立官方摄像头两种条件下各通过两轮。官方 amd64 的 9 组测试通过 8 组。摄像头代理用例中，本机源第二轮和独立摄像头首轮的首次关流都返回 HTTP 200、业务码 `-400` 和 `RtmpMediaSource::getOwnerPoller failed`，整组失败。
- 官方日志显示，关闭 HLS-fMP4 后，三个输出都已注销，随后处理 RTMP 时找不到所属事件线程。另设 `-t 1` 做诊断，不重试首次关流。官方 amd64 两次都报错，但随后媒体列表为空，代理查询返回 `-500`，摄像头仍在线，同名重建后能再次播放。Go 两次都返回成功。客户端可能看到关流失败，实际流已注销。详见 ZLM-27 评论 7749、7752、7756、7762、7764 和 7770。
- 这次观察不放宽返回码和计数断言。跨里程碑全量仍待联验。另有 RTSP 上游已接受 UDP 播放却一直不送媒体时的代理返回和回收差异，由 ZLM-179 跟进。

## M7 详细说明

owl 联调以 CHANGELOG 中带 ★ 的项为完成定义；参考（不修改）上游 owl 的 `pkg/zlm` 与 `internal/core/sms/driver_zlm.go` 中的配置项与 API 调用顺序，在 `conformance/` 中沉淀端到端对照用例。M7 完成即达到「可替换 owl 现用 C++ ZLM」的检查点。
