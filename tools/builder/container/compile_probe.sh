#!/usr/bin/env bash
# 在 builder 容器内把单个探针 .cpp 编译链接并运行，标准输出打到 stdout。
# 链接行从 ninja 已构建的 test_amf 目标抽取，避免 CMake 目标名无法直接传给 g++。

set -e
set -u

PROBE_SRC="$1"
shift || true

WORK_ROOT="${WORK_ROOT:-/work}"
BUILD_DIR="${WORK_ROOT}/ZLMediaKit/linux_build"

# 向 stderr 打印错误信息并以非零退出，统一探针编译失败时的出口。
die() {
    echo "compile_probe: $*" >&2
    exit 1
}

# 从 ninja 抽取 test_amf 的编译/链接行生成探针二进制并执行，参数原样转发。
main() {
    if [ ! -f "${PROBE_SRC}" ]; then
        die "源文件不存在: ${PROBE_SRC}"
    fi
    if [ ! -f "${WORK_ROOT}/.compile-ready" ]; then
        die "上游尚未编译完成或正在编译，请稍后重试（缺少 ${WORK_ROOT}/.compile-ready）"
    fi
    if [ ! -f "${BUILD_DIR}/build.ninja" ]; then
        die "缺少 ninja 构建树，请先 compile"
    fi

    local tmp bin
    tmp="$(mktemp -d /tmp/go-zlm-probe.XXXXXX)"
    bin="${tmp}/probe"
    trap "rm -rf '${tmp}'" EXIT

    if ! PROBE_SRC="${PROBE_SRC}" PROBE_BIN="${bin}" BUILD_DIR="${BUILD_DIR}" python3 <<'PY'
import os
import re
import subprocess
import sys

build_dir = os.environ["BUILD_DIR"]
probe_src = os.environ["PROBE_SRC"]
probe_bin = os.environ["PROBE_BIN"]
template_test = "test_amf"

def ninja_commands(target):
    out = subprocess.check_output(
        ["ninja", "-C", build_dir, "-t", "commands", target],
        text=True,
        stderr=subprocess.STDOUT,
    )
    return [line.strip() for line in out.splitlines() if line.strip()]

lines = ninja_commands(template_test)
compile_lines = [l for l in lines if "test_amf.cpp.o" in l and " -c " in l]
link_lines = [
    l
    for l in lines
    if "test_amf.cpp.o" in l and "release/linux/Release/test_amf" in l
]
if not compile_lines or not link_lines:
    sys.stderr.write("compile_probe: 无法从 ninja 解析 test_amf 编译/链接命令\n")
    sys.exit(1)

probe_obj = os.path.join(os.path.dirname(probe_bin), "probe.o")
compile_cmd = compile_lines[-1]
compile_cmd = compile_cmd.replace(
    "tests/CMakeFiles/test_amf.dir/test_amf.cpp.o", probe_obj
)
compile_cmd = re.sub(r"[^\s]+test_amf\.cpp", probe_src, compile_cmd, count=1)

link_cmd = link_lines[-1]
link_cmd = link_cmd.replace(
    "tests/CMakeFiles/test_amf.dir/test_amf.cpp.o", probe_obj
)
link_cmd = re.sub(
    r" -o /work/ZLMediaKit/release/linux/Release/test_amf\b",
    f" -o {probe_bin}",
    link_cmd,
)
link_cmd = link_cmd.lstrip(": && ").rstrip(" && :")

for cmd in (compile_cmd, link_cmd):
    proc = subprocess.run(cmd, shell=True, cwd=build_dir)
    if proc.returncode != 0:
        sys.exit(proc.returncode)
PY
    then
        die "探针编译或链接失败（编译器输出见上）"
    fi

    "${bin}" "$@"
}

main "$@"