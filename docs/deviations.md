本文件登记 Go 版与官方版**对外可见**的已知差异（范围见 `docs/architecture.md` 的 ADR-017），审查通过后方可写入具体条目。内部实现不同、对外看不出来的差异不登记。

| 模块 | 官方版行为 | Go 版行为 | 原因 |
|------|------------|-----------|------|
| 日志 | 用 `ZLToolKit/src/Util/logger.h` 的 `Logger`、`LogChannel`、`ConsoleChannel`、`FileChannel`、`AsyncLogWriter` 输出，日志有固定的时间、级别、线程、文件行号格式，文件按天和大小切片，保留天数由 `--max_day` 控制 | 用 `log/slog` 输出，格式和文字由 slog 的处理器决定；命令行日志选项照常接受，映射到 slog 级别与日志文件滚动；不比对日志文字 | 用户决定日志全部使用 slog，不使用 ZLM 的日志；HTTP 响应和 Hook 请求里的文字不受影响，仍然和官方版一致 |
