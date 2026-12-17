#!/usr/bin/env bash
# 在 builder 容器内只跑 tests/CMakeLists.txt 白名单门禁用例，输出 ctest 摘要。

set -e
set -u

WORK_ROOT="${WORK_ROOT:-/work}"
BUILD_DIR="${WORK_ROOT}/ZLMediaKit/linux_build"

# 在已编译的 linux_build 目录执行 ctest，只跑 CMake 里启用的门禁用例。
main() {
    if [ ! -d "${BUILD_DIR}" ]; then
        echo "run_ctest_gating: 请先 compile" >&2
        exit 1
    fi
    cd "${BUILD_DIR}"
    ctest --output-on-failure
}

main "$@"