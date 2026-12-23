#!/usr/bin/env bash
set -euo pipefail

# test_rtmp_parallel.sh: 将 RTMP 相关 44 个黑盒用例拆分为 A、B、C 三组并行运行，压缩整批耗时。
# A 组 (18个): 互通、编解码、桥接与客户端交互类用例
# B 组 (16个): 边缘分发、会话边界、鉴权与状态类用例
# C 组 (10个): 协议层报文、超时、并发与重试类用例

TARGET="${ZLM_TARGET:-go}"
echo "开始并行运行 RTMP 全套 44 个黑盒测试 (Target=${TARGET})..."

TMP_DIR="$(mktemp -d "/tmp/rtmp_parallel_XXXXXX")"
trap 'rm -rf "${TMP_DIR}"' EXIT

LOG_A="${TMP_DIR}/group_a.log"
LOG_B="${TMP_DIR}/group_b.log"
LOG_C="${TMP_DIR}/group_c.log"

START_TIME=$(date +%s)

# A 组后台运行 (18个用例)
ZLM_TARGET="${TARGET}" go test -count=1 -timeout 15m ./conformance \
  -run '^TestOwl_|^TestRTMPClientInterop|^TestRTMP_codecs|^TestRTMP_bridge|^TestRTMPToRTSPLive' \
  > "${LOG_A}" 2>&1 &
PID_A=$!

# B 组后台运行 (16个用例)
ZLM_TARGET="${TARGET}" go test -count=1 -timeout 15m ./conformance \
  -run '^TestRTMPEdge|^TestRTMPLongGOP|^TestRTMPMergeWrite|^TestRTMP_muxer|^TestRTMP_hot|^TestRTMP_session|^TestRTMP_auth|^TestRTMP_notFound' \
  > "${LOG_B}" 2>&1 &
PID_B=$!

# C 组后台运行 (10个用例)
ZLM_TARGET="${TARGET}" go test -count=1 -timeout 15m ./conformance \
  -run '^TestRTMP_(amf|chunk|concurrent|control|flowRetry|handshake|metadataFallback|publishRace|sourceBytes|timeout)' \
  > "${LOG_C}" 2>&1 &
PID_C=$!

STATUS_A=0
STATUS_B=0
STATUS_C=0

wait "${PID_A}" || STATUS_A=$?
wait "${PID_B}" || STATUS_B=$?
wait "${PID_C}" || STATUS_C=$?

END_TIME=$(date +%s)
ELAPSED=$((END_TIME - START_TIME))

echo "A 组 (18 用例) 执行完成，状态码: ${STATUS_A}"
echo "B 组 (16 用例) 执行完成，状态码: ${STATUS_B}"
echo "C 组 (10 用例) 执行完成，状态码: ${STATUS_C}"
echo "全套 44 用例并行总墙钟耗时: ${ELAPSED} 秒"

if [ "${STATUS_A}" -ne 0 ]; then
  echo "=== A 组错误日志 ==="
  cat "${LOG_A}"
fi

if [ "${STATUS_B}" -ne 0 ]; then
  echo "=== B 组错误日志 ==="
  cat "${LOG_B}"
fi

if [ "${STATUS_C}" -ne 0 ]; then
  echo "=== C 组错误日志 ==="
  cat "${LOG_C}"
fi

if [ "${STATUS_A}" -ne 0 ] || [ "${STATUS_B}" -ne 0 ] || [ "${STATUS_C}" -ne 0 ]; then
  exit 1
fi

echo "RTMP 全套 44 个黑盒测试全部通过！"
