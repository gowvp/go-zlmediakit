#!/usr/bin/env bash
# 把 ctest 终端输出整理成 docs/upstream-ctest-baseline.md 表格。

set -e
set -u

ZLM_REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
BUILDER_LIB_DIR="$(cd "$(dirname "$0")/lib" && pwd)"
# shellcheck source=tools/builder/lib/common.sh
. "${BUILDER_LIB_DIR}/common.sh"

INPUT="${1:-}"
if [ ! -f "${INPUT}" ]; then
    echo "write_baseline: 需要 ctest 输出文件参数" >&2
    exit 1
fi

OUT="${ZLM_REPO_ROOT}/docs/upstream-ctest-baseline.md"
REF="$(zlm_ref_dir)"
DATE_UTC="$(date -u +"%Y-%m-%d")"
ZLM_HASH="$(git -C "${REF}/ZLMediaKit" rev-parse --short HEAD 2>/dev/null || echo unknown)"
BUILDER_IMG="$(zlm_builder_image)"

export INPUT OUT DATE_UTC ZLM_HASH BUILDER_IMG
python3 <<'PY'
import os
import re
from pathlib import Path

input_path = Path(os.environ["INPUT"])
out_path = Path(os.environ["OUT"])
text = input_path.read_text()
pattern = re.compile(
    r"Test\s+#\d+:\s+(\S+)\s+\.+\s+(Passed|Failed)\s+([\d.]+)\s+sec"
)
rows = []
for m in pattern.finditer(text):
    rows.append((m.group(1), m.group(2).upper(), m.group(3), ""))

gating = [
    "test_av1_rtmp",
    "test_amf",
    "test_hls_cookie_data",
    "test_http_cookie_path_bounds",
    "test_media_source_tracks",
    "test_rtcp_xr_bounds",
    "test_rtmp_audio_bounds",
    "test_rtp_session_bounds",
    "test_sortor",
    "test_stun_attribute_bounds",
    "test_webrtc_regression",
]
by_name = {r[0]: r for r in rows}
lines = [
    "# 上游门禁用例 ctest 基线",
    "",
    f"- 记录日期（UTC）：{os.environ['DATE_UTC']}",
    f"- 参考副本 ZLMediaKit：`{os.environ['ZLM_HASH']}`",
    f"- Builder 镜像：`{os.environ['BUILDER_IMG']}`",
    "- 命令：`tools/builder/build.sh ctest`",
    "- CMake（builder 默认）：`Release`；`ENABLE_TESTS=ON`；`ENABLE_WEBRTC=ON`；`ENABLE_FFMPEG=ON`；`ENABLE_API=OFF`；`ENABLE_PYTHON=OFF`；`ENABLE_SERVER` 默认 `OFF`（见 `docs/probes.md`）",
    "- **libsrtp 差异**：本环境使用 Ubuntu `libsrtp2-dev` **2.5.0**（apt）；官方根目录 `dockerfile` 从源码构建 **v2.3.0**。若 WebRTC 相关门禁用例失败，应先用同版本源码对照，再据实记录，不放宽断言。",
    "",
    "| 用例 | 结果 | 耗时 (s) | 备注 |",
    "|------|------|----------|------|",
]
for name in gating:
    if name in by_name:
        _, result, sec, note = by_name[name]
        if result == "PASSED":
            result = "PASS"
        elif result == "FAILED":
            result = "FAIL"
    else:
        result, sec, note = "MISSING", "-", "ctest 输出中未找到"
    lines.append(f"| {name} | {result} | {sec} | {note} |")

out_path.write_text("\n".join(lines) + "\n")
print(f"write_baseline: 已写入 {out_path}")
PY