# 可运行原型验收记录（ZLM-5）

基线为 `53bbd384a75147a3fc0368c637bb4bf34c2210f9`。本轮核对现有原型和证据，保留未勾项、待实现标记与原有断言。业务联调（ZLM-11）只覆盖原型，尚无完整兼容或线上替换结论。

## 清单和待验项

[CHANGELOG 功能清单](../CHANGELOG.md#功能清单) 共 333 项，勾选 287 项，未勾 46 项。带 ★ 的 59 项中勾选 54 项。逐行提取已勾项末尾测试栏内的路径，512 次引用共 152 个不同路径，含 4 个目录，均存在。文件存在只说明可以定位证据。下表路径从仓库根目录算起，完整引用见各编号原行。未勾项按同一行的前缀列出。

| 类别 | 已勾 / 总数 | 证据入口举例 | 未勾编号及后续核验 |
| --- | --- | --- | --- |
| CLI | 12 / 12 | `internal/cli/cli_test.go` | 无 |
| CFG | 26 / 36 | `conformance/cluster_test.go` | 004、009、013、015、021、024、026、027、030、035 的整节或单键效果待补（#117）。030 所写的 record.filePath 不在默认矩阵中，需与 protocol.mp4_save_path 核对。 |
| API | 68 / 72 | `conformance/apidiff_inproc_test.go` | 034 的 WebRTC 代理查询（#108），053、057、060 的代理暂停、跳转、倍速（#27、#105） |
| HOOK | 22 / 23 | `conformance/static_test.go` | 001 的流量阈值与上报链路（#102、#104） |
| PROTO | 47 / 60 | `conformance/rtsp_live_test.go` | 003、004、006、007、010、012 的 RTSP 组播、HTTP、UDP、鉴权与静音（#27、#105）。051、052、055、056、057、058、060 的域名隔离、按需输出、多轨、先播后推、重连、秒开和流量（#85、#102、#104） |
| CODEC | 23 / 26 | `internal/rtmpmedia/replay_test.go` | 003、006、009 的 H264、H265、AAC 跨容器轨道（#85、#103） |
| REC | 11 / 12 | `conformance/record_mp4_test.go` | 005 的 FLV 录制（#20、#107） |
| PROXY | 13 / 15 | `conformance/stream_proxy_test.go` | 009 的先播后推（#27、#105），013 的 FFmpeg 容器与协议组合（#107） |
| RTP | 21 / 23 | `conformance/rtp_server_test.go` | 008 的转协议和 022 的组播发送（#35、#85、#103） |
| RTC | 15 / 20 | `conformance/webrtc_media_test.go` | 009、015、016、017、018 的 TWCC、秒开、ICE-full、TURN 和单端口多线程（#13、#108） |
| SYS | 17 / 20 | `internal/logx/rolling_test.go` | 003 的 CPU 亲和性按决定保留未勾（#89）。013、014 的回源与组播完整联验待补（#7、#105、#111）。 |
| TEST | 12 / 14 | `internal/rtmpmedia/av1_gate_test.go` | 011、013 分别见下文 #13、#40 |

`TestPendingGoReport` 仍报 **8 处**。报告和标记检查通过只代表检查成功。原标记按基线行号保留，未据此认定整项协议或录制均不可用。

- ZLM-31 的 3 处由 #105 补 Go 进程收发、丢包与扩展编码对照。见 `conformance/rtp_ext_test.go:107`、`conformance/rtp_loss_test.go:406`、`conformance/rtp_packetize_test.go:130`。
- ZLM-23 的 5 处由 #107 补实际录制、扩展编码、AAC 声道边界对照。见 `conformance/mp4write_ext_test.go:59,73`、`conformance/mp4write_test.go:62,167,211`。

## 配置键证据

[配置矩阵](config-keys.md) 的前三列按官方默认金样生成。184 行中有 61 行指向 46 个不同用例，其中 42 行引用 internal 单测，19 行引用 conformance 用例。这里只收录在用例中能定位该键，并有实际行为断言的引用。例子包括监听布局、回源请求参数、Hook 收件、文件内容和播放结果。布局断言只证明监听参数，回源参数断言只证明传给代理的值。用例存在不代表本轮已复跑或所有取值都一致。

第 5 列留空的 123 行就是逐键待核清单。按 [范围说明](../CHANGELOG.md#范围说明) 和项目规则，SRT 5 个、ONVIF 1 个、Python 插件 1 个只保留配置，ZLM-67 不承担对应服务。其余 **116 个**由 #117 联同第 4 列功能卡补证。空白包含只见解析、回显、辅助函数间接设置、已知差异或尚无直接断言的情况。

| 范围 | 未核实数量及后续 |
| --- | --- |
| 基础与 HTTP | api 2、general 11、hook 6、http 7、shell 1（#91、#104、#117） |
| 转协议与媒体 | protocol 21、rtmp 6、rtp 5、rtp_proxy 10、rtsp 7（#85、#102–105、#117） |
| 录制与截图 | ffmpeg 2、hls 2、record 6（#107、#117） |
| WebRTC | rtc 30（#108、#117） |

复核可运行 `go test -count=1 -v ./tools/genconfig`。生成器检查键、顺序、章节和默认值。引用检查验证文件、顶层测试函数及函数中的键名线索，断言是否足够仍须人工判断。重新生成用 `go generate ./internal/config`。

## 上游门禁和脚本

以下前十项的 Go 测试在本轮通过的 internal 短测包中，列出代表入口。结果来自包级日志，未单独重跑上游 C++ 门禁或逐例双端差分。第十一项仍缺完整对应测试。

| 上游门禁 | Go 证据或缺口 |
| --- | --- |
| test_av1_rtmp | `internal/rtmpmedia/av1_gate_test.go:TestAV1RTMP` |
| test_amf | `internal/rtmp/amf_gate_test.go:TestGateAMFNestingLimit` |
| test_hls_cookie_data | `internal/hls/player_test.go:TestPlayerHoldsNoConnection`、同文件 TestPlayerInfoPreservesSession |
| test_http_cookie_path_bounds | `internal/httpfile/httpfile_test.go:TestCookiePathBounds` |
| test_media_source_tracks | `internal/media/muxer_test.go:TestSourceTracksGate` |
| test_rtcp_xr_bounds | `internal/rtp/rtcp_oracle_test.go:TestOracleRTCPParse` |
| test_rtmp_audio_bounds | `internal/rtmpmedia/audio_bounds_test.go:TestOpusShortPackets` |
| test_rtp_session_bounds | `internal/rtpserver/splitter_test.go:TestFindSSRCRewindSafety` |
| test_sortor | `internal/rtp/oracle_test.go:TestOracleSortor` |
| test_stun_attribute_bounds | `internal/webrtc/stun_bounds_test.go:TestStunBounds_ReportedPoc` |
| test_webrtc_regression | TEST-011 未勾，#13、#108 补完整回归 |

`tests/integration/` 下的 `test_av1_rtmp_startup.py` 由 `internal/app/upstream_script_test.go` 用假子进程验证启动逻辑，缺少 python3 会跳过。该项和 `av1_rtmp_metadata.py` 在 CHANGELOG 已勾，`rtmp_setdataframe.py` 未勾。本轮没有三脚本逐一运行的独立日志，#40、#111 补验。

## 已知偏差和风险

按 [差异登记](deviations.md) 的四列数据统计，共 30 条，含「测试里如何放宽」末尾的 2 条 RTMP 记录。下列按 ADR-017 初筛风险，保留原登记的行为和原因。未逐项复核审批，分级与放宽规则由 #111 复核。

- 可能影响可用性（A）。畸形 JSON、默认证书顺序、异常 AAC、HTTP 非法请求及连接关闭、客户端跳转限制和 Cookie、录像与截图目录删除边界、直接 RTP 负载及无输出时解码、AAC 8 声道样本、WebRTC 数据通道和 Keeper 恢复、重复 publish 和超长 AMF。重点核实设备能否播放、连接能否继续使用。重复 publish 时官方进程会退出，Go 版只断开连接。超长 AMF 的官方失败表现未实测。
- 字段与文字（B）。保持连接时的状态文字、Hook 的 id 和头名、对象计数。部分 getStatistic 字段恒为零，按数字形状对照会漏掉数值差异。#102 的非默认超时、流量阈值和 directProxy 热切换也未结清。
- 内部或动态值（C）。日志不比文字，配置默认值只归一化随机 mediaServerId，会话 id 检查格式与递增，线程负载只比较数字形状，FFmpeg 启动失败时日志文件的进程号可变。JSON 注释写回和文件下载缓冲的内部实现见原表。CPU 亲和性仍由 #89 决定，配置调优效果交 #117 核查。
- SRT 端口按范围排除。Opus、fMP4 缺官方金样的部分由 #107 复测。WebRTC 数据通道已记录固定官方镜像和 Go 版行为不同，见 ZLM-15 评论 2638。原表部分理由引用早期输出能力，不能直接作为当前版本的验证结果。

上游 C API、语言绑定、Python 插件、Android/iOS 工程、播放器、打包部署、上游工具及 Postman 集合继续按 CHANGELOG 排除。

## 验证范围

| 命令或检查 | 结果 |
| --- | --- |
| `gofmt -l .`、`go list -test ./...`、`go vet ./...`、`go build ./...` | 基线均通过 |
| `go test -v -count=1 -timeout=4m ./tools/repoguard` | 基线退出 1，仅 `conformance/scenarios/shellwire/shellwire_test.go:181` 丢弃错误，已在 #116（`a398a46`）单独修复。交叉构建子项 Linux 和 macOS 的 amd64、arm64 及 Windows amd64 均通过。 |
| `go test -short -count=1 -timeout=3m ./internal/...` | 基线 43 个包通过 |
| `go test -count=1 -timeout=90s -v ./conformance -run '^Test(APIDiffOwners\|PendingGoReport\|PendingGoMarkers)$'` | 基线三个检查均通过，标记仍有 8 处 |
| `go vet ./tools/genconfig`、`go test -count=1 ./tools/genconfig`、`go test -race -cover -count=1 ./tools/genconfig` | 本卡通过。85.7% 只属于生成工具包，不含 MediaServer 进程。 |

将本卡的三个文件放入 `a398a46` 的隔离副本后，`TestRepo_lintfuncs` 与 `TestRepo_forbiddenWords` 均通过。

完整协议与编码矩阵交 #85。整仓普通测试、Linux 和 macOS 全量 race、Windows 专有分支、被测进程覆盖、双架构官方对照与金样三次稳定性、真实业务长稳均留 #111 和相应里程碑验收。
