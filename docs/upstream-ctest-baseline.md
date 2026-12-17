# 上游门禁用例 ctest 基线

- 记录日期（UTC）：2026-12-18
- 参考副本 ZLMediaKit：`874c96f`
- Builder 镜像：`go-zlm-builder:1-amd64`
- 命令：`tools/builder/build.sh ctest`
- CMake（builder 默认）：`Release`；`ENABLE_TESTS=ON`；`ENABLE_WEBRTC=ON`；`ENABLE_FFMPEG=ON`；`ENABLE_API=OFF`；`ENABLE_PYTHON=OFF`；`ENABLE_SERVER` 默认 `OFF`（见 `docs/probes.md`）
- **libsrtp 差异**：本环境使用 Ubuntu `libsrtp2-dev` **2.5.0**（apt）；官方根目录 `dockerfile` 从源码构建 **v2.3.0**。若 WebRTC 相关门禁用例失败，应先用同版本源码对照，再据实记录，不放宽断言。

| 用例 | 结果 | 耗时 (s) | 备注 |
|------|------|----------|------|
| test_av1_rtmp | PASS | 0.05 |  |
| test_amf | PASS | 0.03 |  |
| test_hls_cookie_data | PASS | 0.05 |  |
| test_http_cookie_path_bounds | PASS | 0.03 |  |
| test_media_source_tracks | PASS | 0.04 |  |
| test_rtcp_xr_bounds | PASS | 0.02 |  |
| test_rtmp_audio_bounds | PASS | 0.04 |  |
| test_rtp_session_bounds | PASS | 0.03 |  |
| test_sortor | PASS | 0.03 |  |
| test_stun_attribute_bounds | PASS | 0.03 |  |
| test_webrtc_regression | PASS | 0.05 |  |
