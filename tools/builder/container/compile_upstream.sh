#!/usr/bin/env bash
# 在 builder 容器内执行：cmake + ninja 编译上游，并导出探针链接脚本。

set -e
set -u

WORK_ROOT="${WORK_ROOT:-/work}"
ZLM_ROOT="${WORK_ROOT}/ZLMediaKit"
BUILD_DIR="${ZLM_ROOT}/linux_build"
JOBS="${ZLM_BUILD_JOBS:-4}"
ENABLE_SERVER="${ZLM_CMAKE_ENABLE_SERVER:-OFF}"

# 从 CMakeCache 读出 INTERNAL 列表变量，写成可被 source 的 shell 片段。
export_probe_deps() {
    local cache="${BUILD_DIR}/CMakeCache.txt"
    local out="${BUILD_DIR}/probe-link.sh"
    if [ ! -f "${cache}" ]; then
        echo "compile_upstream: 缺少 CMakeCache，无法导出探针链接信息" >&2
        return 1
    fi

    local libs_line
    libs_line="$(grep '^MK_LINK_LIBRARIES:INTERNAL=' "${cache}" | sed 's/^MK_LINK_LIBRARIES:INTERNAL=//')"
    local defs_line
    defs_line="$(grep '^MK_COMPILE_DEFINITIONS:INTERNAL=' "${cache}" | sed 's/^MK_COMPILE_DEFINITIONS:INTERNAL=//')"

    cat > "${out}" <<EOF
# 由 compile_upstream.sh 自动生成，勿手改。供 compile_probe.sh source。
ZLM_ROOT="${ZLM_ROOT}"
ZLM_BUILD_DIR="${BUILD_DIR}"
ZLM_PROBE_MK_LINK_LIBRARIES='${libs_line}'
ZLM_PROBE_MK_COMPILE_DEFINITIONS='${defs_line}'
EOF

    chmod +x "${out}"
    # 标记编译完成且产物可用（与锁配合，run.sh 会检查）。
    date -u +"%Y-%m-%dT%H:%M:%SZ" > "${WORK_ROOT}/.compile-ready"
}

# 按指纹与 cmake 选项决定是否需要 reconfigure，再 ninja 编译并写出探针链接脚本。
main() {
    if [ ! -f "${ZLM_ROOT}/CMakeLists.txt" ]; then
        echo "compile_upstream: 请先 sync，缺少 ${ZLM_ROOT}" >&2
        exit 1
    fi

    mkdir -p "${BUILD_DIR}"
    cd "${BUILD_DIR}"

    local options_line="ENABLE_SERVER=${ENABLE_SERVER}"
    local need_configure=1
    local fp_match=0
    local opts_match=0
    if [ -f "${BUILD_DIR}/build.ninja" ] && [ -f "${WORK_ROOT}/.ref-fingerprint" ]; then
        if [ -f "${WORK_ROOT}/.configured-fingerprint" ] && \
            cmp -s "${WORK_ROOT}/.ref-fingerprint" "${WORK_ROOT}/.configured-fingerprint"; then
            fp_match=1
        fi
        if [ -f "${WORK_ROOT}/.configured-options" ] && \
            [ "$(cat "${WORK_ROOT}/.configured-options")" = "${options_line}" ]; then
            opts_match=1
        fi
        if [ "${fp_match}" = "1" ] && [ "${opts_match}" = "1" ]; then
            need_configure=0
        fi
    fi

    local server_flag="${ENABLE_SERVER}"
    if [ "${need_configure}" = "1" ]; then
        cmake -G Ninja .. \
            -DCMAKE_BUILD_TYPE=Release \
            -DCMAKE_EXPORT_COMPILE_COMMANDS=ON \
            -DENABLE_WEBRTC=ON \
            -DENABLE_FFMPEG=ON \
            -DENABLE_TESTS=ON \
            -DENABLE_API=OFF \
            -DENABLE_PYTHON=OFF \
            -DENABLE_SERVER="${server_flag}"
        if [ -f "${WORK_ROOT}/.ref-fingerprint" ]; then
            cp "${WORK_ROOT}/.ref-fingerprint" "${WORK_ROOT}/.configured-fingerprint"
        fi
        printf '%s' "${options_line}" > "${WORK_ROOT}/.configured-options"
        # 指纹或选项变化后旧就绪标记作废，避免 run.sh 误用半成品。
        rm -f "${WORK_ROOT}/.compile-ready"
    fi

    ninja -j "${JOBS}"
    export_probe_deps
    echo "compile_upstream: 完成，产物在 ${ZLM_ROOT}/release/linux/Release"
}

main "$@"