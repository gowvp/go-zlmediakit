本文件登记 Go 版与官方版**对外可见**的已知差异（范围见 `docs/architecture.md` 的 ADR-017），审查通过后方可写入具体条目。内部实现不同、对外看不出来的差异不登记。

| 模块 | 官方版行为 | Go 版行为 | 原因 |
|------|------------|-----------|------|
| 日志 | 用 `ZLToolKit/src/Util/logger.h` 的 `Logger`、`LogChannel`、`ConsoleChannel`、`FileChannel`、`AsyncLogWriter` 输出，日志有固定的时间、级别、线程、文件行号格式，文件按天和大小切片，保留天数由 `--max_day` 控制 | 用 `log/slog` 输出，格式和文字由 slog 的处理器决定；命令行日志选项照常接受，映射到 slog 级别与日志文件滚动；不比对日志文字 | 用户决定日志全部使用 slog，不使用 ZLM 的日志；HTTP 响应和 Hook 请求里的文字不受影响，仍然和官方版一致 |
| 请求体 / Hook 响应体的 JSON 解析 | 用 jsoncpp 解析：请求体走遗留 `Reader`，Hook 响应走 `CharReader`。二者都接受注释、字符串里的裸控制字符、根值后的多余内容；还额外接受 `-Infinity`、`1.`、`-.5`、`--1` 这类数字写法；`CharReader` 另外接受尾逗号和 UTF-8 BOM；孤立的代理项转义（如 `\uD800`）会被拒绝；键和冒号之间的注释会被拒绝；`01` 解析为 1 | 用 `encoding/json` 解析（`internal/jsonx.Parse`），只兼容注释、字符串里的裸控制字符、根值后的多余内容和 1000 层嵌套上限；其余写法按标准 JSON 处理：上述畸形数字写法、尾逗号、BOM 被拒绝，孤立的代理项转义被接受并替换为 U+FFFD，键和冒号之间的注释被放行，根值 `01` 解析为 0 | 这些写法只有手写出来的畸形文本才会出现，正常客户端发送标准 JSON；不为它们自己写一套 JSON 解析器（`internal/jsonx/parse_test.go` 的 `parseDeviations` 逐条列出并校验） |
| 解析后再写回的 JSON | 被解析的文本里的注释会被保留，并随 `toStyledString()` 写回响应 | 不保留注释 | 响应只回显业务字段，不会回显带注释的请求体；Go 版不实现 `Json::Value` |
| 配置系统（内部结构） | 用 `mINI` 类、`variant` 类型转换和 `GET_CONFIG` 宏读写配置，值转换交给 C++ `stringstream` | 用 `internal/config`：不可变快照 + 订阅，值转换按官方版实测结果（`testdata/golden/probes/mini_variant.json`）自己实现；对外行为无差异（`config.ini` 读出与写回逐字节一致，键与默认值逐项一致） | 内部结构按 Go 的写法组织，对外看不出来；此行仅按功能卡要求登记，便于核对 |
| SRT 端口 | 默认配置下官方版会在 UDP 9000（`srt.port`）上监听 SRT 服务 | 不监听 `srt.port`，该端口没有任何服务 | SRT 是永久不做的功能（见 README「范围说明」）；监听布局对照金样 `testdata/golden/net/listen_ports.json` 时显式排除 UDP 9000（`internal/netx/layout_test.go` 的 `srtUDPPort`） |
| 会话 id 里的 fd | 会话 id 是 `<自增序号>-<套接字 fd>`，fd 是 C++ 进程里真实的文件描述符 | 格式相同，fd 是 Go 进程里真实的套接字 fd（Windows 上是句柄值） | fd 数值本来就随进程和环境变化，客户端不应依赖；序号部分和官方版一样从 1 递增 |
| 证书文件夹的加载顺序 | 加载 `-s` 指向的文件夹时按 `readdir` 的顺序逐个加载，顺序随文件系统而异；最后加载成功的证书是默认证书 | 按文件名字典序加载，最后加载成功的证书是默认证书 | `readdir` 顺序在不同系统、不同文件系统上本来就不确定，没有可复现的目标；字典序可预测（`internal/tlsconf/store_test.go` 的 `TestLoadPath_Dir`） |
| AAC 多帧 ADTS 包的时间戳推算 | 采样率为 0（AudioSpecificConfig 解析不出采样率）时，对一个含多帧的 ADTS 包做 `1024*1000/采样率` 会整数除零，进程崩溃 | `AACTrack.Input` 返回 `ErrAACZeroSampleRate`，进程继续运行，该包第一帧已转发 | 让进程因一个畸形码流崩溃没有可复现的目标，也不是任何客户端能依赖的行为（`internal/media/track_test.go` 的 `TestAACTrackErrors`） |
