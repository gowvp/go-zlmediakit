# 配置生效复验

[配置键矩阵](config-keys.md) 给出官方默认值和每个测试的入口。本表用于判断该证据究竟验证到哪一步。列出的操作可以用于复验或继续补测，只有最后一列写明的结果已经观察过。任何单项通过都不能给 SYS-003 整项打勾。

本轮按键统计，双端 86 个，专项 8 个，Go 侧 62 个，差异 2 个，待核 1 个，未支持 18 个，明确排除 7 个。双端和专项只确认列出的行为，不能按 184 个键全通过统计。

## 怎么看结果

- 原证以 2da743 为准。184 个键中 119 个原来没有引用，23 个指向黑盒，35 个指向组件，7 个只到端口布局或参数传递。全部键都能追溯到默认金样。默认值、配置回读、布局和传参不单独证明实际效果。
- 双端表示在官方和 Go 两端观察到该键影响的具体行为。组件只验证 Go 侧的具体行为，可能用到本地子进程或真实网络。差异保留两端仍不同的结果。专项表示双端运行了通过公共函数设置配置的用例，键没有直接写在顶层测试里，因此不强填主表的测试位置。待核表示缺少关键对照，原引用若仍有定位价值就保留。
- 未支持表示按当前 Go 源码没有找到对应功能入口或实际消费，仅说明该特定开关的范围。它不代表底层库没有类似功能，也不算已证实缺陷。排除只涉及项目明确不实现的协议或插件。
- 同一键可能覆盖多个效果。可复用的是写明的效果，例如端口可连、鉴权回调实收、媒体注册。仅凭这些结果不能推断持续播放、容量或真实设备兼容。未写明的反向切换、临界值、存量连接和平台一律不算已验证。

## 复验入口

1. 在隔离工作树中，安装 Docker、FFmpeg、ffprobe，使用仓库锁定的官方镜像。金样比对默认使用 Linux amd64，Go 运行在 macOS arm64。Linux arm64 官方镜像在版本字符串中写入另一构建时刻，影响 Server、User-Agent、部分 404 正文、Shell 和 SDP。保留原始失败记录，再按金样平台复验。没有覆盖原文件或忽略这些字段。
2. 从配置键矩阵取得对应测试，用下方命令运行。需要追加覆盖率时给 Go 黑盒指定独立的 ZLM_COVER_DIR。竞态检查同时设置 GOFLAGS=-race，并核对测试台实际构建的子进程。复验旧金样时不要设置 ZLM_RECORD=1。
3. 补验待核项时先在新进程以默认值操作一次。只变该键，调用 setServerConfig 后用同一连接和一个新连接重复操作，再反向切回。以相同配置文件重启后再验。受保护的路径只通过隔离文件配置，密钥使用一次性值。观察条件写在各行，零值含义以实际协议为准。

```sh
go test -count=1 -v ./tools/genconfig
go test -count=1 -v ./internal/app -run '^TestConfigPortsRestart$'
cases='^TestConfigEffects(HTTP|Hooks|Outputs)$'
ZLM_TARGET=oracle ZLM_ORACLE_PLATFORM=linux/amd64 ZLM_REQUIRE_DOCKER=1 go test -count=1 -v -parallel 1 ./conformance -run "$cases"
ZLM_TARGET=go go test -count=1 -v -parallel 1 ./conformance -run "$cases"
```

### 端口步骤

单独的网络命名空间中只绑定 127.0.0.1。按 TestConfigPortsRestart 中的顺序为 14 个键各分配一个端口。官方实测使用 25000 至 25013，另用 25014 管理。Go 测试从可用端口块取值。测试用例把 RTP 代理的下一端口留给只使用 TCP 的 Shell。RTC 和 RTP 相邻的情况单独记录。

先只开管理端口，依次写入全部开启、仅开管理端口、全部开启。每次 changed 为 14。检查热改前后与重启后两种状态。TCP 实连，UDP 用独占绑定探测，RTP 同时查 TCP 和 UDP。每次热改都保留旧监听，使用同一文件重启后才切换。Go 另有端口占用、退出释放和实际协议测试。原来的布局线索在 internal/netx/layout_test.go 的 TestLayout_FromLoadedConfig 和 TestLayout_ZeroAndInvalidPorts。

**相邻端口（#178）**。只开 HTTP 25000、RTC UDP 25008 和常驻 RTP，服务使用两个线程。在旧基线 2da743 上，RTP 25007 会使 Go 在创建 RTCP 时报告地址已占用，退出 255。原失败证据保留。含 #178 的 c0ed61 上按原顺序复验，Linux arm64 隔离网络中的两端都能以 RTP 25006 或 25007 启动，RTC 均监听 25008。14 键相邻和分离两组在官方与 Go 进程各重启三次，共 28 轮监听检查。macOS 还验证了 RTP、RTCP 或 RTC 被外部独占时正确拒绝启动，释放后可重用。

[相邻端口播放测试](../conformance/adjacent_ports_test.go) 从常驻 RTP 送入真实 H264，再通过 WHEP 收帧。官方 RTP 22804 对应选中的 UDP 22805，Go 为 28180 和 28181。两端均解码 320×240、12 帧，时间戳跨度 667 毫秒。端口来自每轮动态分配，不要求固定。

### 实测边界

- 既有 TestRTSPSLive 在官方目标上会跳过，该用例没有使用测试台的 RTSPS 映射。另在官方 Linux arm64 镜像中禁用外网，只绑 127.0.0.1，配置 rtsp.port=0、rtsp.sslport=25003。按同用例的 FFmpeg 推流参数访问 rtsps://127.0.0.1:25003/live/tls31，ffprobe 读取一秒，实解 H264 320×240 共 25 帧和 AAC 44100 Hz 共 44 帧。原跳过单列。
- rtsp.directProxy 的旧连接按 [#105 已登记行为](deviations.md) 比较。官方 0→1 时旧视频 EOF，旧重封装流注销，三秒内 DESCRIBE 没有响应。1→0 时旧直通流仍能查到，但旧视频连接三秒未收新包。本轮 Go 两个方向都能沿用旧视频连接，切换只影响新流和重推。连续切换的三路分别解码 69、75、70 帧，各 3 秒，均无丢帧。官方最后一路解码 71 帧，旧流异常单独保留。
- 热改密钥时，官方在拒绝旧密钥后断开连接，反向切换使用另一条已通过新密钥鉴权的连接。字符集变更时曾出现两处差异。#177 修复后，同样的 20 条观测都和原三录金样一致。设值当次仍用旧字符集，后续请求才改用新字符集。
- 播放与缺流回调按 east、north、禁用、west 切换。每次访问不同流，避免复用播放会话。Go 两档等待实测约 302、1202、1202、303 毫秒。两端都在禁用期间收到零次回调。
- 三路 RTMP 输入交错切换输出。先后登记 RTSP 与 fMP4、TS 与 fMP4、RTSP 与 TS，保留原生 RTMP。每次都复查存量注册并在停推后等注销。此项不验解码。
- 组件的关键线索还包括 internal/app/proxy_replay_test.go 的 TestProxyReplayReload、internal/httpx/server_test.go 的 TestOversizedBodyIs413 和 internal/hook/media_test.go 的 TestStreamNoneReader。它们分别验证代理重建、请求体边界和无人回调的处理，不等于双端完整链路。
- WebRTC 参数以 internal/webrtc/config.go、engine.go、answer.go 和实际测试为准。能进入 Settings 但没找到后续消费者的参数单列。RTP 收流的原生负载限制见[已登记差异](deviations.md)与 internal/rtpserver/gb28181.go。HTTP 和录制的缓存、上传与分块还需核对具体入口，不能以文件可读代替。

### 补验范围

- 基线 c0ed61 已包含 #103、#104、#105、#177、#178。原有验收中的失败和后续复验分别记录。以下入口可在两端按测试名执行，组件只跑 Go。
- #104 使用 TestRTMPReplace 和 TestRTMPReplaceOwnership。发布回调把流名改为同一目标后，覆盖先连接后写入、先登记者保留、失败者不抢占和关流后可复用。单流改名是 Hook 响应字段，不新增 config.ini 键。
- #103 使用 TestRTPExtPlayback 和 TestRTPSenderVOD。前者按 200 字节 MTU 观察 JPEG 和 AV1 分片以及损坏后的解码恢复，后者在空注册表里按文件路径打开源。未从这些结果推断高负载下的传输性能。
- 回源组件使用回环 HTTP-FLV 源站。超时测试在列表中配置两个相同的源站地址，验证总时限分摊。重试测试先发包含元数据的 FLV，然后断流，再次请求返回 404。FFmpeg 命令测试使用受控子进程核实参数、进程号和日志，不代表实际转码结果。

```sh
go test -count=1 -p 1 -race -v ./internal/webapi ./internal/rtpserver ./internal/webrtc -run '^TestConfig(G711Duration|PSPayload|ICETimeout)$'
go test -count=1 -p 1 -race ./internal/app ./internal/media ./internal/rtpserver ./internal/rtmpmedia ./internal/vod ./internal/webrtc ./internal/ffmpeg -run '^Test(Config(OriginTimeout|OriginRetries|ListenIP|PortPool|UDPBuffer|ReaderEvent|TrackWait|UnreadyFrames|FrameHistory|PSMerge|Enhanced|Repeat|ICEInterface)|RTCOutputDemand|SourceRestart|MuxerModifyStamp(System)?|MuxerPacedSender|MuxerSetupRecordMP4AsPlayer|TURNAuth|ReceiveNACK|RetransmitWindow)$'
```

本轮另在 Go 宿主跑了 TestRTSP_auth 和 TestRTCP2PPolicy。前者把两种质询和错误凭证对照既有官方金样，后者使用两个独立进程检查实际 ICE 选路和解码。没有把这两个额外用例当作本轮双端结果。UDP 内核读值测试只在 Linux 和 macOS 构建，本轮实测平台为 macOS。

### #111 可以复用的专项入口

对照台用例分别以 ZLM_TARGET=oracle 和 ZLM_TARGET=go 执行。组件用例只跑 Go。媒体首帧、解码与断流只按下面的具体测试判读。需要稳定性、吞吐或其他平台结论时，须另做对应实测。

| 入口 | 实际观察 | 不能由此推出 |
| --- | --- | --- |
| TestRTSPDirectProxyToggle、TestRTSPDirectProxyContinuity | 0→1、1→0、0→1→0 分别检查旧连接和新流，结合 [已登记差异](deviations.md) 判读 | API 回报 changed=1 不能证明存量还在播放 |
| TestDemand | 默认、按需和 Hook 覆盖三组，按收到的首帧亮度判断 RTSP、TS、fMP4 是否回放无人时的缓存 | 不覆盖 RTMP 和 HLS |
| TestMuxer_noneReaderEvent、TestMuxer_autoClose | 区分无人事件和实际关流 | 不证明修改配置后存量流会切换策略 |
| TestRecordMuteAudio、TestRecord_fmp4、TestMP4SamplePeriod | 录制轨道、分片结构和新旧点播的结束时刻 | 不代替录像目录权限、跨流隔离和长稳 |
| TestRTMP_hotTimeout、TestRTMP_flowRetry | 向两个方向切换握手和空闲时限，独立检查回调重投间隔 | 不证明大并发下的延迟 |

```sh
media='^(TestRTSPDirectProxy(Toggle|Continuity)|TestDemand|TestMuxer_(noneReaderEvent|autoClose)|TestRecordMuteAudio|TestRecord_fmp4|TestMP4SamplePeriod|TestRTMP_(hotTimeout|flowRetry))$'
ZLM_TARGET=oracle ZLM_ORACLE_PLATFORM=linux/amd64 ZLM_REQUIRE_DOCKER=1 go test -count=1 -v -parallel 1 -timeout 15m ./conformance -run "$media"
ZLM_TARGET=go go test -count=1 -v -parallel 1 -timeout 15m ./conformance -run "$media"
go test -count=1 -race -cover ./internal/hls ./internal/rtpserver ./internal/webrtc -run '^TestConfig(SegmentBuffer|HLSStorage|RTPOutputs|PacketLimits|TCPPacketLimit|AnswerParams)$'
```

专项路径为 [conformance/demand_test.go](../conformance/demand_test.go) 的 TestDemand 和 [conformance/muxer_test.go](../conformance/muxer_test.go) 的 TestMuxer_noneReaderEvent、TestMuxer_autoClose。前者在 demandServer 里按协议生成键名，后两者在 muxerNoneReaderOptions 设置开关和回调。另有 [TestStreamProxyReplay](../conformance/stream_proxy_replay_test.go) 通过 startReplay 配置代理重连，[TestRTCArgs 和 TestRTCArgsFeedback](../conformance/webrtc_args_test.go) 通过 argsServer 配置候选优先级和反馈。主表保留原引用检查规则，不把间接设置的用例当作顶层直接设值。

## 逐键场景

### api

| 键名 | 责任卡 | 本轮 | 原证 | 操作和预期 | 结果和边界 |
| --- | --- | --- | --- | --- | --- |
| `api.apiDebug` | ZLM-57 | 未支持 | 空 | 0→1 调 version，核对调试日志是否出现请求摘要。 | 只涉及日志，Go 无同名开关消费，不能用 API 成功代替。 |
| `api.defaultSnap` | ZLM-21 | 组件 | 组件 | 指定隔离目录的 logo，配置不存在的 ffmpeg 后请求截图，应收到该文件。 | 已比回退图片，未验热改。 |
| `api.downloadRoot` | ZLM-57 | 组件 | 组件 | 在授权目录与相邻目录各放文件，下载目录内文件并尝试越界。 | 目录下载和范围响应已验，热改受保护。 |
| `api.secret` | ZLM-57 | 双端 | 空 | 用密钥 A 建连接，改 B 再改 A，各轮用新旧密钥和无密钥调 version。 | 两方向均拒绝旧密钥，缺失、错误均 -100。 |
| `api.snapRoot` | ZLM-21 | 双端 | 黑盒 | 改为 ./www/mysnap，抓取同一视频，检查截图只进新目录。 | 已查目录和旧目录缺失。 |

### cluster

| 键名 | 责任卡 | 本轮 | 原证 | 操作和预期 | 结果和边界 |
| --- | --- | --- | --- | --- | --- |
| `cluster.origin_url` | ZLM-7 | 双端 | 组件 | 配置真实 RTMP 源站，分别播放回源流和本地流。 | 回源可解码，不误发额外的无人或缺流通知。本地流仍通知。 |
| `cluster.retry_count` | ZLM-7 | 组件 | 配置 | 真实 HTTP-FLV 首次返回媒体，第二次回 404，分别设 0 和 1。 | 断流后源站总请求数为 1 和 2，最终代理注销。 |
| `cluster.timeout_sec` | ZLM-7 | 组件 | 配置 | 两个源平分 1 秒，源站挂起首包，观察服务端实际取消请求的时刻。 | 约 500 毫秒取消，首包未到时添加失败。 |

### ffmpeg

| 键名 | 责任卡 | 本轮 | 原证 | 操作和预期 | 结果和边界 |
| --- | --- | --- | --- | --- | --- |
| `ffmpeg.bin` | ZLM-21 | 双端 | 黑盒 | 指定不存在的程序请求截图，核对失败或回退图片，恢复有效路径后重试。 | 已核缺失路径，运行时禁止改写。 |
| `ffmpeg.cmd` | ZLM-10 | 组件 | 空 | 模板包含引号和空格，启动受控子进程并读取实际参数文件。 | 参数正确，未据此证明第三方转码质量。 |
| `ffmpeg.log` | ZLM-21 | 双端 | 黑盒 | 日志路径改自定义前缀再置空，执行截图后核对文件名和禁写。 | 两种启动配置均观察磁盘文件。 |
| `ffmpeg.restart_sec` | ZLM-10 | 组件 | 空 | 设 0 后让子进程异常退出，设 1 后保持运行。 | 都观察到 PID 替换和日志，移除后进程退出。 |
| `ffmpeg.snap` | ZLM-21 | 双端 | 黑盒 | 模板加 scale=320:180，调用 getSnap 并检查输出 JPEG 尺寸。 | 真实缩放截图，运行时禁止改写。 |

### general

| 键名 | 责任卡 | 本轮 | 原证 | 操作和预期 | 结果和边界 |
| --- | --- | --- | --- | --- | --- |
| `general.broadcast_player_count_changed` | ZLM-50 | 组件 | 空 | 按 0、1 触发零观众事件，检查复用器通知。 | 关闭时无通知，开启时收到一次 0，不代替外部回调。 |
| `general.check_nvidia_dev` | ZLM-21 | 未支持 | 空 | 在有和没有 NVIDIA 设备的机器各设 0、1，选硬件编码并检查实际编码器。 | Go 未见同名内置硬件探测路径，本机无对应设备。 |
| `general.enableVhost` | ZLM-51 | 双端 | 组件 | 保持 URI 相同，切换 Host，核对按虚拟主机隔离的文件或 404。 | 已核静态文件分流和 HLS 目录，未核在途切换。 |
| `general.enable_ffmpeg_log` | ZLM-21 | 未支持 | 空 | 开关设 0、1，输入损坏媒体，观察内置 FFmpeg 日志。 | Go 未见同名内置日志开关，外部 ffmpeg.log 单列。 |
| `general.flowThreshold` | ZLM-49 | 双端 | 组件 | 发布期间双向改阈值后结束连接，核对 on_flow_report。2 KB 另试 2047 和 2048 字节。 | 实际回调与组件边界分开核对。 |
| `general.listen_ip` | ZLM-63 | 组件 | 配置 | 回环地址热改为带端口的非法值，重启再恢复。 | 旧端口可服务，非法配置重启退出 255，恢复后可用。未验跨网卡。 |
| `general.maxStreamWaitMS` | ZLM-51 | 双端 | 空 | 将缺流等待从 300 改到 1200 再回 300 毫秒，每次请求不同的缺流索引。 | 两端短档约 0.3 秒、长档约 1.2 秒，都回 404。 |
| `general.mediaServerId` | ZLM-67 | 双端 | 空 | 按 east、north、west 在线改名并请求缺流，读取播放和缺流回调 JSON。 | 实收实例号随新请求变化。 |
| `general.mergeWriteMS` | ZLM-63、ZLM-152 | 双端 | 黑盒 | RTMP 推送固定媒体，切换 0、合并窗口并双向热改，记录客户端分批收包。 | 已查合并行为，未作吞吐容量结论。 |
| `general.resetWhenRePlay` | ZLM-52 | 专项 | 空 | 设 0 和 1，主动断开源站，恢复后检查原观众与新观众。 | 0 保留原解码连接，1 关闭并重建。重试耗尽后代理回收。 |
| `general.streamNoneReaderDelayMS` | ZLM-50 | 组件 | 组件 | 设 50 毫秒，最后一位观众退出后计时等待无人回调，再安排中途重连。 | 已验 RTP 无人关闭，未验中途重连。 |
| `general.unready_frame_cache` | ZLM-52 | 组件 | 空 | 视频未就绪，先送 5 个音频帧，缓存设 3、4，超时后查看补发。 | 上限 3 时只补第 5 帧，上限 4 时补齐全部。 |
| `general.wait_add_track_ms` | ZLM-52 | 组件 | 空 | 只声明一条音轨，补轨等待设 100 毫秒，按 99、100、101 毫秒送帧。 | 可控时钟下超过 100 毫秒才就绪。 |
| `general.wait_audio_track_data_ms` | ZLM-52 | 组件 | 空 | 音轨始终无数据，设 100 毫秒，按 99、100、101 毫秒检查轨道。 | 可控时钟下超过 100 毫秒才移除空音轨。 |
| `general.wait_track_ready_ms` | ZLM-52 | 组件 | 空 | 声明音视频但只送音频，设 100 毫秒，观察 99、100、101 毫秒。 | 可控时钟下超过 100 毫秒才保留音轨并就绪。 |

### hls

| 键名 | 责任卡 | 本轮 | 原证 | 操作和预期 | 结果和边界 |
| --- | --- | --- | --- | --- | --- |
| `hls.broadcastRecordTs` | ZLM-26 | 双端 | 组件 | 0、1 各生成 TS 切片，数 on_record_ts 并比较路径。 | 已核开启后的通知，未核关闭后的零通知。 |
| `hls.deleteDelaySec` | ZLM-26 | 双端 | 黑盒 | 设置 5 秒后关流，检查 ENDLIST、注销和目录最终删除。 | 通过事件检查收尾，未卡秒级上下界。 |
| `hls.fastRegister` | ZLM-26 | 双端 | 黑盒 | 设 1，以短 GOP 推流，对比第一片与索引。 | 只核首片和磁盘索引。 |
| `hls.fileBufSize` | ZLM-26 | 组件 | 空 | 设 0 和 4096，各写 5 字节，关闭前后读切片文件。 | 关闭前分别有 5 和 0 字节，关闭后内容相同。 |
| `hls.fmp4SegExt` | ZLM-24 | 组件 | 空 | 设 m4s、.m4s、../x、.ts 和超长值，检查真实切片器生成的文件名。 | 合法后缀 .m4s，非法回退 .mp4，未查双端。 |
| `hls.programDateTime` | ZLM-26 | 双端 | 黑盒 | 开关 0、1 分别检查播放列表中的 PROGRAM-DATE-TIME。 | 已验开启的时间标签。 |
| `hls.segDelay` | ZLM-26 | 双端 | 组件 | 设延迟段数，推足多个 GOP，比较实时索引和延迟索引尾片。 | 已核双索引内容。 |
| `hls.segDur` | ZLM-26 | 双端 | 黑盒 | 设 1、3、0 秒输入相同 GOP，比较片长和索引变化。 | 磁盘与索引已对照。 |
| `hls.segKeep` | ZLM-26 | 双端 | 组件 | 开启保留后关流，比较磁盘片数和播放窗口，检查小时目录 vod.m3u8。 | 已核文件保留。 |
| `hls.segNum` | ZLM-26 | 双端 | 组件 | 设 2 和 0，检查索引条目上限与无滚动模式。 | 已核窗口和磁盘文件。 |
| `hls.segRetain` | ZLM-26 | 双端 | 黑盒 | 设窗口 2、额外保留 1，再设保留 0，比较移出索引的磁盘片。 | 已核索引外文件保留。 |

### hook

| 键名 | 责任卡 | 本轮 | 原证 | 操作和预期 | 结果和边界 |
| --- | --- | --- | --- | --- | --- |
| `hook.alive_interval` | ZLM-56 | 组件 | 组件 | 心跳间隔设 0.05 秒，等三次通知后停发。 | 已验重复和停止，未核间隔精度。 |
| `hook.enable` | ZLM-56 | 双端 | 组件 | 保留有效 URL，播放缺流时 1→0→1。 | 实收次数 2→0→2。 |
| `hook.on_flow_report` | ZLM-49 | 双端 | 空 | 设 1 KB 阈值，发布再退出，接收器首次回 500。 | 实收同一路报告两次。 |
| `hook.on_http_access` | ZLM-59 | 组件 | 组件 | 配置文件鉴权回调，分别拒绝和放行 downloadFile。 | 已核回调和访问结果。 |
| `hook.on_play` | ZLM-49 | 双端 | 空 | 更换播放回调地址，请求不同缺流索引。 | 实收对应的/play 路径，禁用无请求。 |
| `hook.on_publish` | ZLM-49 | 组件 | 组件 | 发布鉴权回拒绝、超时和非法内容，检查许可。 | 已核错误传播。 |
| `hook.on_record_mp4` | ZLM-23 | 组件 | 组件 | 投递录像事件，核对路径、大小和时间。 | 已核请求体，文件另验。 |
| `hook.on_record_ts` | ZLM-26 | 双端 | 组件 | 生成 TS 事件，核对地址和切片大小。 | 已核真实切片和请求体，未验写片中途改址。 |
| `hook.on_rtp_server_timeout` | ZLM-37 | 双端 | 组件 | 开空闲接收端口不发包，等回调并查端口列表。 | 实收通知后列表为空。 |
| `hook.on_rtsp_auth` | ZLM-30 | 组件 | 组件 | 设置认证地址，分别给出凭证和拒绝，观察认证结果。 | 已核实际回调。 |
| `hook.on_rtsp_realm` | ZLM-30 | 组件 | 组件 | 设置认证域地址，比较空域和非空域是否触发认证。 | 已核域与认证交互。 |
| `hook.on_send_rtp_stopped` | ZLM-36 | 组件 | 组件 | 停止发送，核对回调中的流和停止原因。 | 已核请求体。 |
| `hook.on_server_exited` | ZLM-56 | 组件 | 组件 | 启用后触发退出事件，与默认关闭比较。 | 接收器收到退出通知。 |
| `hook.on_server_keepalive` | ZLM-56 | 组件 | 组件 | 心跳由 A 热改 B，连续两次停止，观察计数。 | B 收到，停止后不增加。 |
| `hook.on_server_started` | ZLM-56 | 组件 | 组件 | 启动时配置 URL，另试总开关关闭和空地址。 | 已核负载，关闭或空地址不发。 |
| `hook.on_shell_login` | ZLM-8 | 组件 | 组件 | 发送登录事件，核对账户和会话，观察许可。 | 已验登录回调。 |
| `hook.on_stream_changed` | ZLM-49 | 双端 | 空 | 只订阅 RTSP，发布 RTMP 双轨再停推。 | 实收 RTSP 注册注销，无 RTMP 事件。 |
| `hook.on_stream_none_reader` | ZLM-49 | 专项 | 空 | 配置回调并在无人时等待通知，与实际下线分别核对。 | 两种关闭策略都通知，组件另测 close 真假。 |
| `hook.on_stream_not_found` | ZLM-49 | 双端 | 空 | 热改缺流 URL，观察不同索引的/miss 请求。 | 实收对应路径和实例，关闭不发。 |
| `hook.retry` | ZLM-56 | 双端 | 组件 | 设 1，接收器首次回 500 再观察重投。 | 已核失败重投，组件另核错误分类。 |
| `hook.retry_delay` | ZLM-56 | 双端 | 空 | 设 11 秒，接收器回 500，计时第二次实收。 | 相同流名，间隔不少于 10 秒。 |
| `hook.stream_changed_schemas` | ZLM-49 | 双端 | 组件 | 指定 rtsp 后发布 RTMP，比较两类事件。 | 只实收 RTSP 注册和注销。 |
| `hook.timeoutSec` | ZLM-56 | 组件 | 组件 | 设 0.3 秒，慢推流鉴权服务应超时。 | 已核超时错误。 |

### http

| 键名 | 责任卡 | 本轮 | 原证 | 操作和预期 | 结果和边界 |
| --- | --- | --- | --- | --- | --- |
| `http.allow_ip_range` | ZLM-59 | 双端 | 组件 | 允许范围改为排除客户端，再调受保护 API。 | 同一密钥被拒，不能从该地址改回。 |
| `http.allow_origins` | ZLM-59 | 双端 | 组件 | 带 Origin 查缺失页面，通配→空→通配。 | 存量与新连接均回显→无→回显。 |
| `http.charSet` | ZLM-60 | 双端 | 空 | utf-8→gb2312→utf-8，检查改值当次和后续 Content-Type。 | #177 修复后当次响应使用旧字符集，后续请求使用新值。 |
| `http.dirMenu` | ZLM-59 | 双端 | 组件 | 禁用菜单，访问有无索引的目录。 | 无索引 404，有首页仍可读。 |
| `http.forbidCacheSuffix` | ZLM-59 | 未支持 | 空 | 设 .html 再清空，替换同名隔离文件并跟踪映射缓存复用。 | 官方按后缀控制文件缓存，Go 未见同名消费。 |
| `http.forwarded_ip_header` | ZLM-59 | 双端 | 组件 | 指定 X-Real-IP，从不同转发地址访问受限文件。 | 已核文件访问，不外推 API。 |
| `http.keepAliveSecond` | ZLM-60 | 组件 | 组件 | 同连接改 30→7 秒，检查下个请求的 Keep-Alive。 | 已核响应头，未计空闲断开。 |
| `http.maxReqSize` | ZLM-60 | 差异 | 空 | 设 100，分别发送 100 和 101 字节的 POST 请求，检查回复和连接。 | Go 组件 TestOversizedBodyIs413 回 404 和 413，官方差异见 deviations。 |
| `http.maxUploadSize` | ZLM-60 | 未支持 | 空 | 自定义上传体发送上限前后一个字节及未知长度，核对 413 和残留。 | 官方只对自定义 HttpBody 生效，Go 未见对应入口。 |
| `http.notFound` | ZLM-60 | 双端 | 空 | 缺失页正文 alpha→beta→alpha，在旧连接和新连接查看。 | 均切回，重复设置 changed=0。 |
| `http.port` | ZLM-60 | 双端 | 配置 | 管理端口 A、B 互换，热改旧地址仍可连，重启换地址。 | 已验端口迁移和占用。 |
| `http.rootPath` | ZLM-59 | 双端 | 组件 | 根目录改子目录，按相对 URL 取文件。 | 已核启动映射和 Go 组件重载。 |
| `http.sendBufSize` | ZLM-60 | 未支持 | 空 | 用 4KiB、64KiB 下载大文件，比较读取分块和摘要。 | 官方控制分块，Go 未见按此键分块。 |
| `http.sslport` | ZLM-60 | 双端 | 空 | 按端口步骤启停 TLS 监听，另验 HTTPS 和占用。 | TCP 监听随重启切换。 |
| `http.virtualPath` | ZLM-59 | 双端 | 组件 | 将虚拟前缀映射到独立目录，比较错误映射和原路径。 | 已核文件访问。 |

### multicast

| 键名 | 责任卡 | 本轮 | 原证 | 操作和预期 | 结果和边界 |
| --- | --- | --- | --- | --- | --- |
| `multicast.addrMax` | ZLM-7 | 双端 | 黑盒 | 上界 239.23.7.2，三路双轨依次 SETUP，核对地址。 | 已验上界与回收复用。 |
| `multicast.addrMin` | ZLM-7 | 双端 | 黑盒 | 下界 239.23.7.1，三路双轨依次 SETUP，核对起始地址。 | 已验下界与回收复用。 |
| `multicast.udpTTL` | ZLM-7 | 双端 | 黑盒 | 设 0，SETUP 组播并读 Transport 头。 | 协商 TTL 为 0，未验 IP 包头。 |

### onvif

| 键名 | 责任卡 | 本轮 | 原证 | 操作和预期 | 结果和边界 |
| --- | --- | --- | --- | --- | --- |
| `onvif.port` | ZLM-67（只保留配置，功能不在范围内） | 排除 | 空 | 只核键保留和默认值 3702。 | 项目排除 ONVIF。 |

### protocol

| 键名 | 责任卡 | 本轮 | 原证 | 操作和预期 | 结果和边界 |
| --- | --- | --- | --- | --- | --- |
| `protocol.add_mute_audio` | ZLM-50 | 双端 | 空 | 输入纯视频，各录一段，分别启用和禁用静音轨。 | 已比较实际轨道。 |
| `protocol.auto_close` | ZLM-50 | 专项 | 空 | 分别设 0、1，等无人回调后检查在线状态。 | 0 保持流，1 自动关流，未核存量切换。 |
| `protocol.continue_push_ms` | ZLM-50 | 双端 | 空 | 保留 4 秒，断线后跨 TLS 续推，再等保留期结束。 | 旧观众收到续推双轨，超时后原名可重建。 |
| `protocol.enable_audio` | ZLM-50 | 双端 | 空 | 在直通和重封装下禁用、覆盖并恢复音频。 | 核对媒体 API 的音轨与真实播放连接的音频包，不能只按列表判断。 |
| `protocol.enable_fmp4` | ZLM-50 | 双端 | 空 | RTMP 三路依次设 1、1、0，逐轮查 fmp4 注册和注销。 | 旧流保持原集合，未验播放。 |
| `protocol.enable_hls` | ZLM-50 | 双端 | 黑盒 | 禁用后推 150 帧，查目录、索引和 RTSP 状态。 | HLS 无目录、404，RTSP 在线。 |
| `protocol.enable_hls_fmp4` | ZLM-50 | 组件 | 空 | RTP 输入两批 PS，按 1、0 比较 hls.fmp4 和 hls 注册。 | 已验动态注册集合，未验 fMP4 切片可播。 |
| `protocol.enable_mp4` | ZLM-50 | 双端 | 空 | 设 1 自动录制，与设 0 后调用 startRecord 比较。 | 已查录像事件和文件。 |
| `protocol.enable_rtmp` | ZLM-50 | 组件 | 空 | RTP 输入两批 PS，按 0、1 比较转出注册。 | 已验 RTMP 注册有无，未验播放。 |
| `protocol.enable_rtsp` | ZLM-50 | 双端 | 空 | RTMP 三路依次设 1、0、1，查新旧流的 RTSP 注册。 | 存量不变，反向恢复。 |
| `protocol.enable_ts` | ZLM-50 | 双端 | 空 | RTMP 三路依次设 0、1、1，查新旧流的 TS 注册。 | 已验注册和注销，未验播放。 |
| `protocol.fmp4_demand` | ZLM-50 | 专项 | 空 | 无观众推黑帧，接入后推白帧，按 0、1 对比首帧。 | TestDemand 已解码两轮，按需首帧为白色，默认回放黑色。 |
| `protocol.hls_demand` | ZLM-50 | 组件 | 空 | 从 0 改 1，新旧流都降到零观众，再恢复一位。 | 新流清索引、停写、恢复接帧，原流索引保留。 |
| `protocol.hls_save_path` | ZLM-26 | 组件 | 空 | 保存根目录从 first 改为 second，观察新旧流的索引文件。 | 两个目录各有真实索引，清理第二路后第一路仍在。 |
| `protocol.modify_stamp` | ZLM-50 | 组件 | 空 | 设 0、1、2，输入大幅偏移时间戳，比较转出 DTS。 | 验原值、相对值。系统时间另见 TestMuxerModifyStampSystem。 |
| `protocol.mp4_as_player` | ZLM-50 | 组件 | 空 | 设 1 后停止 MP4 录制，检查无人计时。 | 停录触发一次计时，未核外部 API 人数。 |
| `protocol.mp4_max_second` | ZLM-23 | 双端 | 空 | 自动录像设 1 秒，连续送 3.5 秒，比较关键帧边界和总帧数。 | 已核分片和文件。 |
| `protocol.mp4_save_path` | ZLM-23 | 双端 | 空 | 改为 ./fixture，三份不同录像分别从 RTMP、RTSP、HTTP 请求。 | 三个入口均从自定义路径按需加载并解码。 |
| `protocol.paced_sender_ms` | ZLM-50 | 组件 | 空 | 设 30 毫秒，写入首批视频后推进可控时钟。 | 触发定时器前无输出，推进 50 毫秒后输出。 |
| `protocol.rtmp_demand` | ZLM-50 | 组件 | 空 | 设 1，输入 Opus，等待首个观众订阅再退出。 | 首帧登记后暂停，订阅恢复，离开后清空。TestRTSPMergeDemand 的双端结果只覆盖 UDP 分组。 |
| `protocol.rtsp_demand` | ZLM-50 | 专项 | 空 | 黑白帧交替，设 0、1 和 Hook 覆盖，比较 RTSP 首帧。 | TestDemand 已解码两轮，按需首帧为白色，默认回放黑色。 |
| `protocol.ts_demand` | ZLM-50 | 专项 | 空 | 黑白帧交替，设 0、1 和 Hook 覆盖，比较 TS 首帧。 | TestDemand 已解码两轮，按需首帧为白色，默认回放黑色。 |

### python

| 键名 | 责任卡 | 本轮 | 原证 | 操作和预期 | 结果和边界 |
| --- | --- | --- | --- | --- | --- |
| `python.plugin` | ZLM-67（只保留配置，功能不在范围内） | 排除 | 空 | 改路径只核键保留。 | 项目排除 Python 插件。 |

### record

| 键名 | 责任卡 | 本轮 | 原证 | 操作和预期 | 结果和边界 |
| --- | --- | --- | --- | --- | --- |
| `record.appName` | ZLM-22 | 双端 | 空 | 把录像应用改为 live，再从空注册表打开不同 MP4。 | 主动和被动发送均可取到录像，已有同名直播不被替换。 |
| `record.enableFmp4` | ZLM-25 | 双端 | 空 | 自动和手动各录两份，检查 moof、mdat 和时间线。 | 已查实际文件封装。 |
| `record.fastStart` | ZLM-25 | 双端 | 空 | 普通 MP4 设 0、1，比较 moov 和 mdat 顺序，另查分片模式。 | 已查文件盒顺序。 |
| `record.fileBufSize` | ZLM-25 | 未支持 | 空 | 4KiB 与 64KiB 写同一段 MP4，跟踪写调用和可播性。 | Go 录制器未见这个键的消费。 |
| `record.fileRepeat` | ZLM-22 | 组件 | 空 | 按需播放两秒录像，设循环并加速至四倍，订阅实际帧。 | 收到重复首关键帧，仍可主动关闭。 |
| `record.sampleMS` | ZLM-22 | 双端 | 空 | 点播采样从 1000 改为 100 毫秒，比较新旧流各自结束时刻。 | 短周期流先下线，旧流保留原周期。 |

### rtc

| 键名 | 责任卡 | 本轮 | 原证 | 操作和预期 | 结果和边界 |
| --- | --- | --- | --- | --- | --- |
| `rtc.bfilter` | ZLM-19 | 双端 | 黑盒 | 含 B 帧输入设 0、1，再切无 B 帧，对比接收端画面和帧序。 | 已验过滤和非 B 帧对照。 |
| `rtc.datachannel_echo` | ZLM-15 | 双端 | 黑盒 | 设 0 和 1，建数据通道并发送载荷，比较回显。 | 已核开关。 |
| `rtc.enableTurn` | ZLM-14 | 组件 | 空 | 在真实 TCP 端口发起中继分配，分别禁用、使用错误凭证和正确凭证。 | 仅开启且凭证正确时分配成功。 |
| `rtc.externIP` | ZLM-19 | 双端 | 空 | 空值与两个指定地址分别发两次 offer，检查候选地址。 | 已核候选，不代表公网可达。 |
| `rtc.icePort` | ZLM-14 | 双端 | 配置 | 按端口步骤启停 UDP，再用 TURN 客户端分配中继。 | 已核监听和中继收发，未核热改中继保留。 |
| `rtc.icePwd` | ZLM-14 | 双端 | 黑盒 | 用指定密码完整质询分配，两个客户端互发。 | 中继实收，未验错误密码切换。 |
| `rtc.iceSessionTimeoutSec` | ZLM-14 | 组件 | 空 | 以 1、3、1 秒创建三路连接，前两路建链后只阻断 STUN，第三路保持正常。 | 回环 UDP 实测最后收包到 ICE 断开约 1.30、4.49 秒，包含最长半个周期的轮询。正常对照另收到 22 个 STUN，仍连接。未启用媒体超时。 |
| `rtc.iceTcpPort` | ZLM-14 | 双端 | 空 | 按端口步骤启停 ICE 的 TCP 监听。 | 只核端口，不证明 TCP 中继。 |
| `rtc.iceTransportPolicy` | ZLM-14 | 组件 | 空 | 同机两台 Go 服务设 0、1、2，核对实际候选对和双向媒体。 | 强制中继时没有 TURN 就不上线，有中继时按策略收流和解码。未重测官方。 |
| `rtc.iceUfrag` | ZLM-14 | 双端 | 黑盒 | 替换账号，两个客户端完整质询和分配，核对中继地址。 | 已验正确账号，未验旧账号失效。 |
| `rtc.interfaces` | ZLM-19 | 组件 | 空 | 主动端网卡设为回环、不存在的名称，再切回回环。 | 真实 SDP 出现 127.0.0.1、无候选、重新出现，未测物理多网卡路由。 |
| `rtc.jitterAudioMaxCache` | ZLM-16 | 未支持 | 空 | 配 2 和 10，乱序送 3 包音频，核对缓存溢出和输出顺序。 | 仅见 Settings 读取。 |
| `rtc.jitterAudioMaxJump` | ZLM-16 | 未支持 | 空 | 配 2 和 5，音频序号跳 3，比较丢弃和重排。 | 仅见 Settings 读取。 |
| `rtc.jitterAudioMaxMS` | ZLM-16 | 未支持 | 空 | 设 100 与 300 毫秒，推迟 200 毫秒送缺包，比较音频输出时间。 | 仅见 Settings 读取。 |
| `rtc.maxRtpCacheMS` | ZLM-16 | 组件 | 空 | 发 100 包后同时请求第 1 和 100 包，时长从 5000 改为 100 毫秒。 | 大窗口先重发 1，短窗口只先收到 100。 |
| `rtc.maxRtpCacheSize` | ZLM-16 | 组件 | 空 | 保持时长为 5000 毫秒，缓存设 2、90、128，追索首尾包。 | 小窗口先收到 100，大窗口先收到 1。 |
| `rtc.max_bitrate` | ZLM-16 | 组件 | 空 | 设 0→1500→0，核对播放应答中的 x-google-max-bitrate。 | fmtp 参数按设置增删，未验发送码率。 |
| `rtc.max_stun_retry` | ZLM-14 | 未支持 | 空 | 设 1 和 3，阻断 STUN 应答并统计实发次数和失败时刻。 | 仅见 Settings 读取。 |
| `rtc.min_bitrate` | ZLM-16 | 组件 | 空 | 设 0→300→0，核对播放应答中的 x-google-min-bitrate。 | fmtp 参数按设置增删，未验发送码率。 |
| `rtc.nackAudioRtpSize` | ZLM-16 | 未支持 | 空 | 设 2 和 4，音频缺一包后继续送 3 包，查首次 NACK。 | 仅见 Settings 读取。 |
| `rtc.nackIntervalRatio` | ZLM-16 | 未支持 | 空 | 固定 RTT，设 1 与 2，比较第二次 NACK 间隔。 | 仅见 Settings 读取。 |
| `rtc.nackMaxCount` | ZLM-16 | 组件 | 空 | 从 70 包中去掉 2 和 68，按 1 和 2 两档检查实际 NACK。 | 窗口内缺包各收到 1 或 2 次请求。 |
| `rtc.nackMaxMS` | ZLM-16 | 未支持 | 空 | 设 200 与 1000 毫秒，暂停补发，比较末次 NACK。 | 仅见 Settings 读取。 |
| `rtc.nackMaxSize` | ZLM-16 | 组件 | 空 | 设 64、128，发送 70 包时去掉第 2 和 68 包。 | 短窗口只请求 68，长窗口同时请求 2 和 68。 |
| `rtc.nackRtpSize` | ZLM-16 | 未支持 | 空 | 设 2 和 8，视频缺一包后送 3 包，查首次 NACK。 | 仅见 Settings 读取。 |
| `rtc.port` | ZLM-18 | 双端 | 空 | 按端口步骤切换 UDP，另验证 RTC 紧邻 RTP。 | 相邻和分离都能启动。WHEP 实收相邻 UDP 上的 H264。 |
| `rtc.port_range` | ZLM-19 | 组件 | 空 | 指定独立 UDP 端口范围，用 TCP 客户端申请中继。 | 实际分配位于该范围内，未核耗尽。 |
| `rtc.preferredCodecA` | ZLM-19 | 组件 | 空 | 保持同一 offer，反转 PCMA 与 PCMU 顺序后还原。 | 无源应答保留编码 PCMA→PCMU→PCMA，未验活动流选码。 |
| `rtc.preferredCodecV` | ZLM-19 | 组件 | 空 | 保持同一 offer，反转 H264 与 VP8 顺序后还原。 | 无源应答保留编码 H264→VP8→H264，未验活动流选码。 |
| `rtc.preferred_tcp` | ZLM-14 | 专项 | 空 | 配置优先 TCP，再用请求参数覆盖为 0。 | UDP 优先级保持 110，TCP 从 115 变为 105。仅核候选声明。 |
| `rtc.rembBitRate` | ZLM-16 | 专项 | 空 | 配置 400000，再用请求参数分别覆盖为 800000、256000 和 0。 | 收到各档实际 REMB。请求值 0 时协商 TWCC。 |
| `rtc.signalingPort` | ZLM-15 | 双端 | 配置 | 按端口步骤启停信令 TCP 监听。 | 已核实连，未验信令会话。 |
| `rtc.signalingSslPort` | ZLM-15 | 双端 | 空 | 按端口步骤启停信令 TLS 监听。 | 已核实连，未验握手。 |
| `rtc.start_bitrate` | ZLM-16 | 组件 | 空 | 设 0→800→0，核对播放应答中的 x-google-start-bitrate。 | fmtp 参数按设置增删，未验发送码率。 |
| `rtc.tcpPort` | ZLM-14 | 双端 | 空 | 按端口步骤启停 TCP，限制仅 TCP 并核对实际候选对。 | 已验端口和 H264 收帧。 |
| `rtc.timeoutSec` | ZLM-18 | 双端 | 黑盒 | 设 2 秒，连接后禁用 RTCP 反馈，收帧并观察读者数回落。 | 收到媒体后超时释放。 |

### rtmp

| 键名 | 责任卡 | 本轮 | 原证 | 操作和预期 | 结果和边界 |
| --- | --- | --- | --- | --- | --- |
| `rtmp.directProxy` | ZLM-45 | 双端 | 空 | 在线切换 1、0，推双轨媒体并交错配置音频和单流 Hook。 | 对照直通和重封装的首批媒体包、音轨登记及恢复。另测同名冲突和重推。 |
| `rtmp.enhanced` | ZLM-46 | 组件 | 空 | 同一配置 0→1→0，每轮用 H265 轨道创建新复用器。 | 旧格式序列头切到 hvc1 后恢复，未核存量连接。 |
| `rtmp.handshakeSecond` | ZLM-45 | 双端 | 空 | 同一未握手连接上把 15 改 1 再反向试，检查服务端断开。 | 已核两个方向。 |
| `rtmp.keepAliveSecond` | ZLM-45 | 双端 | 空 | 已发布但空闲时 15→1 与 1→15，观察连接存活。 | 已核两个方向。 |
| `rtmp.port` | ZLM-45 | 双端 | 空 | 按端口步骤切换 TCP，另用 RTMP 实际发布。 | 已验监听与冲突退出。 |
| `rtmp.sslport` | ZLM-45 | 双端 | 空 | 按端口步骤切换 TLS，另验 RTMPS 启动端口冲突。 | 已验监听与冲突退出。 |

### rtp

| 键名 | 责任卡 | 本轮 | 原证 | 操作和预期 | 结果和边界 |
| --- | --- | --- | --- | --- | --- |
| `rtp.audioMtuSize` | ZLM-33 | 组件 | 空 | 设 600 和 300，输入 1000 字节 AAC 帧，比较分包数。 | 统计打包路径分别为 2 包和 4 包，未抓网络报文。 |
| `rtp.h264_stap_a` | ZLM-33 | 组件 | 空 | 关闭和开启聚合，传入 2 字节 NAL，观察交织包长度。 | 统计打包路径分别为 18 和 21 字节，未抓网络报文。 |
| `rtp.lowLatency` | ZLM-33 | 组件 | 空 | 设 1 和 0，送两个不同时间戳的 NAL，比较首次出包。 | 低延迟立即出包，关闭后等下个时间戳，限统计路径。 |
| `rtp.rtpMaxSize` | ZLM-34 | 组件 | 空 | 设 1KiB，送 1023、1024、1025 字节 TCP 封装 RTP 包。 | 前两个创建收流对象，超限触发重同步。 |
| `rtp.videoMtuSize` | ZLM-33 | 双端 | 空 | 设置小 MTU 并关闭直通，发 JPEG、AV1 和丢片、畸形序列。 | 真实播放端收到分片，异常后的末两帧仍可解码。 |

### rtp_proxy

| 键名 | 责任卡 | 本轮 | 原证 | 操作和预期 | 结果和边界 |
| --- | --- | --- | --- | --- | --- |
| `rtp_proxy.dumpDir` | ZLM-37 | 组件 | 组件 | 配隔离目录，送 PS 流并关闭，核对转储文件和内容。 | 已查实际文件。 |
| `rtp_proxy.gop_cache` | ZLM-37 | 组件 | 空 | 推四组 GOP 后首次订阅，分别保留 1 和 4 组。 | 首次回放的关键帧时间分别是 3000 和 0 毫秒。 |
| `rtp_proxy.h264_pt` | ZLM-37 | 未支持 | 空 | 将 h264_pt 改到 110，发送对应的原生负载，核对轨道与解码。 | gb28181.go 按键识别并忽略直接编码，未证明直收可用。 |
| `rtp_proxy.h265_pt` | ZLM-37 | 未支持 | 空 | 将 h265_pt 改到 110，发送对应的原生负载，核对轨道与解码。 | gb28181.go 按键识别并忽略直接编码，未证明直收可用。 |
| `rtp_proxy.merge_frame` | ZLM-37 | 组件 | 空 | 同时间戳输入两段视频，后一段无起始码，对比 0 与 1。 | 关闭时回调两次，开启时一次，载荷完整。 |
| `rtp_proxy.opus_pt` | ZLM-37 | 未支持 | 空 | 将 opus_pt 改到 110，发送对应的原生负载，核对轨道与解码。 | gb28181.go 按键识别并忽略直接编码，未证明直收可用。 |
| `rtp_proxy.port` | ZLM-37 | 双端 | 空 | 按端口步骤检查 UDP 与 TCP，再试 RTC 使用下一端口。 | 两端均正常启动，常驻端口收流后能从相邻 RTC 端口解码。 |
| `rtp_proxy.port_range` | ZLM-37 | 组件 | 空 | 只允许两对端口，实际申请三次并关闭首路，再次申请。 | 第三次报耗尽，释放后重用首个偶数端口。 |
| `rtp_proxy.ps_pt` | ZLM-37 | 待核 | 空 | 设置 96、113，分别用两种 PT 发相同的 PS，检查实际轨道。 | Go 的 TestConfigPSPayload 四组各发 32 个 UDP 包，均登记单轨 H264。官方 src/Rtp/GB28181Process.cpp 第 136 行只决定是否警告，随后仍走 PS 或 TS 回退。尚无官方实测，也没有能归因于该键的媒体变化。 |
| `rtp_proxy.rtp_g711_dur_ms` | ZLM-36 | 组件 | 空 | 通过 HTTP 依次设置 0、20、100、20 毫秒，每次为同一条 8 kHz 单声道音轨启动新的 RTP 外发。 | 各收三个连续 UDP 包，每包依次有 160、160、800、160 个样本，时间戳增量等于样本数。零值回退到 20 毫秒，已启动的发送器保留原设置。未验真实设备。 |
| `rtp_proxy.timeoutSec` | ZLM-37 | 双端 | 黑盒 | 开端口不送包，跨等待时限，查回调和端口释放。 | 两端都收到超时事件且列表为空。 |
| `rtp_proxy.udp_recv_socket_buffer` | ZLM-37 | 组件 | 空 | 设 0、4096、65536，对比 UDP 接收端与同机独立套接字的 SO_RCVBUF。 | macOS 读到 786896、4096、65536，均与对照相同。不可外推其他内核。 |

### rtsp

| 键名 | 责任卡 | 本轮 | 原证 | 操作和预期 | 结果和边界 |
| --- | --- | --- | --- | --- | --- |
| `rtsp.authBasic` | ZLM-30 | 双端 | 空 | 开启 Basic 认证，检查 RTSP 隧道实际质询和回调。 | 隧道客户端解码和回调通过。Go 另用 TestRTSP_auth 对照 Digest、Basic 及错误凭证的金样。 |
| `rtsp.directProxy` | ZLM-139 | 差异 | 黑盒 | 按 0→1→0 接入三路，比较旧读者、新流和同名重推。 | 已登记官方注销和停包，Go 保留存量连接。 |
| `rtsp.handshakeSecond` | ZLM-31 | 双端 | 空 | 设 1 秒，分别挂空闲单边和配对隧道，观察 EOF。 | 已核握手超时释放。 |
| `rtsp.keepAliveSecond` | ZLM-31 | 双端 | 空 | 保活设 1 秒，关闭 POST 端，观察两个周期。 | GET 连接持续收到新视频。另用 TestRTSPLimits 核空闲端超时。 |
| `rtsp.lowLatency` | ZLM-31、ZLM-152 | 双端 | 黑盒 | 固定合并窗口，切换 0、1 并记录音视频收包批次。 | 已核热改和分批。 |
| `rtsp.port` | ZLM-31 | 双端 | 空 | 按端口步骤切换 TCP，再用 RTSP 隧道握手。 | 已核实际监听。 |
| `rtsp.rtpTransportType` | ZLM-31 | 双端 | 空 | 设 0 和 1，分别用 TCP、UDP 方式 SETUP，观察播放或 461。 | 已核代理协商和回收。 |
| `rtsp.sslport` | ZLM-31 | 双端 | 配置 | 启停 TLS 监听，走 RTSPS 推流和播放。 | 两端均验 TCP 端口，独立实解见上方说明。 |

### shell

| 键名 | 责任卡 | 本轮 | 原证 | 操作和预期 | 结果和边界 |
| --- | --- | --- | --- | --- | --- |
| `shell.maxReqSize` | ZLM-8 | 双端 | 黑盒 | 长连接热改上限，分别发送边界、零值和负值请求。 | 已核命令处理与断开。 |
| `shell.port` | ZLM-8 | 双端 | 空 | 按端口步骤切换，开启时读取登录横幅，另验占用。 | 已核 TCP 监听。 |

### srt

| 键名 | 责任卡 | 本轮 | 原证 | 操作和预期 | 结果和边界 |
| --- | --- | --- | --- | --- | --- |
| `srt.latencyMul` | ZLM-67（只保留配置，功能不在范围内） | 排除 | 空 | 只核默认倍率保留。 | 项目排除 SRT。 |
| `srt.passPhrase` | ZLM-67（只保留配置，功能不在范围内） | 排除 | 空 | 只核配置键存在，不设真实密钥。 | 项目排除 SRT。 |
| `srt.pktBufSize` | ZLM-67（只保留配置，功能不在范围内） | 排除 | 空 | 只核包缓存默认值保留。 | 项目排除 SRT。 |
| `srt.port` | ZLM-67（只保留配置，功能不在范围内） | 排除 | 空 | 只核端口配置保留，不启动服务。 | 项目排除 SRT。 |
| `srt.timeoutSec` | ZLM-67（只保留配置，功能不在范围内） | 排除 | 空 | 只核超时键保留。 | 项目排除 SRT。 |
