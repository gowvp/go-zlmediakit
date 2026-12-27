# 原业务配置的混合压力对照

在仓库根目录使用 Bash。只启动测试台自建的实例，不连接外部服务。需要 Go、FFmpeg、ffprobe 和 Docker。macOS 还要有 lsof。Go 服务在 macOS 或 Linux 原生运行，官方版用固定 Linux 镜像。Windows 交叉编译不能当作 Windows 运行结果。

## 复验

`zlmsoak` 是专用测试构建标签。它在 MediaServer 内每秒输出一次 `runtime.NumGoroutine()`，计数包含采样者自身。常规构建不含该代码。GOFLAGS 会传给测试台启动的子构建，单独在外层加 `-race` 无法证明服务启用了竞态检测。

```bash
set -eu
mkdir -p tmp
out=$(mktemp -d tmp/mixed.XXXXXX)
echo "$out"
git rev-parse HEAD > "$out/head"
go version > "$out/go-version"

# 先验证缺帧、停滞和错误轨道会被识别。
go test -count=1 -race -tags=zlmsoak -run '^TestMixedSample$' ./conformance

# 每次分配独立的端口和目录。两种官方架构、Go 普通进程及 Go 竞态进程分别保留日志和退出码。
run_mixed_soak() {
  local mode=$1 target=$2 arch=$3 flags=-tags=zlmsoak status=0
  local log="$out/$mode-$target-$arch"
  if [ "$mode" = race ]; then flags="$flags -race"; fi
  GOFLAGS="$flags" GORACE=halt_on_error=1 ZLM_TARGET="$target" ZLM_RECORD=0 \
    ZLM_REQUIRE_DOCKER=1 ZLM_ORACLE_PLATFORM="linux/$arch" ZLM_MIXED="$mode" \
    go test -v -count=1 -timeout 40m -run '^TestMixedSoak$' ./conformance \
      > "$log.log" 2>&1 || status=$?
  echo "$status" > "$log.exit"
  return "$status"
}

run_mixed_soak smoke oracle amd64
run_mixed_soak smoke go native
run_mixed_soak soak oracle amd64
run_mixed_soak soak oracle arm64
run_mixed_soak soak go native
run_mixed_soak race go native
```

`smoke` 仅测 20 秒链路。正式 `soak` 持续 30 分钟，`race` 持续 10 分钟。三者都等所有接收端解码出帧后开始计时。金样只存稳定的业务请求、应答、配置和实收轨道。录制时在独立工作区按[金样流程](testing.md#录制与比对)对官方版用 `ZLM_RECORD=1` 连跑三次 `smoke`，每个架构内用 cmp 逐字节比对。官方 amd64 和 arm64 的构建时间分别为 12:43:58 和 12:51:33，影响响应头、404 内容与配置摘要。`testdata/golden/conformance/TestMixedSoak.json` 用于 amd64 和 Go，`TestMixedSoak_arm64.json` 用于官方 arm64。长稳的时间、帧数和进程指标随调度变化，原始数值留在各自日志，不能由金样替代。

## 怎么读日志

1. 复用 `TestOwl_SetupConfig` 的 38 键，先读配置，再写入，RTC 从关闭变为开启后重启前台实例并回读。Hook 由本地测试接收端放行，保活和超时均为 10 秒，无人观看延时 30 秒。
2. 用 `TestOwl_ClientMedia` 的参数从同一个 RTMP 双轨源建立 20 个独立拉流代理。所有代理各接一个 RTMP 播放端，第一路另接 MP4 录像和 HLS-fMP4 播放。五个独立的 GB28181 模拟端按 15 fps 发送 H.264 PS/RTP，每路两个 Pion 客户端用 WebRTC 解密接收。没有接入 SIP 服务或物理摄像头。
3. 日志中 `frames` 的每一对数依次为视频和音频的累计实收帧数，按 FFmpeg 解码后的 framecrc 计数。前 20 对为 owl11、proxy01 至 proxy19。随后 10 对为 gb0 至 gb4 两轮，只有视频。最后一对为 HLS-fMP4。视频必须为 320×240，双轨音频必须为 44100 Hz。每 10 秒检查各轨道计数增长和录像状态，最终核对成片路径、大小、全片解码和 ffprobe 视频帧数。
4. `sample` 记录 RSS（KiB）、FD 数和 goroutine。官方容器取 PID 1 的 /proc，goroutines=0 表示不适用。Go 端从测试台启动句柄确定进程，取 ps、系统文件描述符和服务自身采样。不同系统的绝对内存值受运行时、平台和转译影响，应分别查看趋势。
5. 收尾时读者在线，按 RTSP 单入口逐一关闭代理，再断开播放器、关闭 GB 收流口并检查注销。长稳和竞态在停止后继续采样 40 秒，检查媒体列表已空。最后要求前台进程正常退出。该回收顺序不能证明无 schema 并发关流的响应一致。
