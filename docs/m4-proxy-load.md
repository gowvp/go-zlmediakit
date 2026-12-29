# RTSP 拉流代理 20×5 验收

在干净检出的仓库根目录执行。需要 Go、FFmpeg（含 libx264）、ffprobe 和 Docker。Go 服务在 Linux 或 macOS 原生运行，使用 ps 采样。官方版从固定镜像启动。两端都从独立的官方容器拉取摄像头流。请给 100 个单线程 FFmpeg 解码进程留足资源，两个目标分开跑。

```bash
# 先验证少读者、停滞、倒退和错轨能被识别。
go test -count=1 -race -tags=zlmsoak -run '^Test(M4ProxyWindow|MixedSample)$' ./conformance

# arm64 主机使用 linux/arm64，amd64 主机改成 linux/amd64。
export ZLM_ORACLE_PLATFORM=linux/arm64 ZLM_REQUIRE_DOCKER=1 ZLM_RECORD=0
ZLM_TARGET=go go test -count=1 -v -tags=zlmsoak -timeout 5m -run '^TestM4Proxy20x5$' ./conformance
ZLM_TARGET=oracle go test -count=1 -v -tags=zlmsoak -timeout 5m -run '^TestM4Proxy20x5$' ./conformance
```

[测试入口](../conformance/m4_proxy_load_test.go)向同一摄像头建立 20 个代理，每个代理有 5 个独立的 RTSP TCP 播放连接。全部读者都解出 320×240 视频和 44.1 kHz 音频后才开始采样。每 2 秒核对一次每路人数和每名读者的两轨新增帧数，共 10 轮。`min_video`、`min_audio` 分别是该轮 100 人中最少的新增视频帧数、音频帧数。任一读者退出或任一轨未推进都失败。

每轮记录 CPU 百分比和 RSS（KiB）。Go 用实际进程的 ps 数据，官方用 docker stats 的容器 CPU 和容器内 PID 1 的 VmRSS。两个平台的 CPU 采样算法不同，不据此比较性能高低。最后要求所有播放器退出、代理及媒体注销、源端读者归零。测试日志须有 10 条 window 记录、回收确认、PASS 和退出码 0。旧的临时采样只验证过双轨收包，不能代替这个解码验收。
