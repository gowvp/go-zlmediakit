#!/usr/bin/env bash
# 在 builder 容器里编译并运行 C++ 探针，stdout 原样回到宿主机。
# 使用 volume 上的共享锁；compile 独占时本脚本会阻塞等待。

set -e
set -u

PROBES_DIR="$(cd "$(dirname "$0")" && pwd)"
BUILDER_LIB_DIR="$(cd "$(dirname "$0")/../builder/lib" && pwd)"
ZLM_REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
# shellcheck source=tools/builder/lib/common.sh
. "${BUILDER_LIB_DIR}/common.sh"

# 打印 run.sh 用法到 stderr，参数不足时由 main 调用。
usage() {
    echo "用法: tools/probes/run.sh <探针.cpp> [-- 探针参数...]" >&2
}

# 校验探针路径与参考副本后，在共享锁下编译运行探针并把 stdout 接到宿主机。
main() {
    if [ $# -lt 1 ]; then
        usage
        exit 1
    fi

    local probe_host="$1"
    shift
    local pass_str=""
    if [ "${1:-}" = "--" ]; then
        shift
        while [ $# -gt 0 ]; do
            pass_str="${pass_str} $(printf '%q' "$1")"
            shift
        done
    fi

    if [ ! -f "${probe_host}" ]; then
        echo "run.sh: 找不到探针文件: ${probe_host}" >&2
        exit 1
    fi

    local probe_abs
    probe_abs="$(cd "$(dirname "${probe_host}")" && pwd)/$(basename "${probe_host}")"

    zlm_assert_ref_layout
    local vol
    vol="$(zlm_builder_volume_name)"
    local platform
    platform="$(zlm_docker_platform)"
    local image
    image="$(zlm_builder_image)"
    local ref
    ref="$(zlm_ref_dir)"
    local container_dir="${ZLM_REPO_ROOT}/tools/builder/container"

    if ! docker volume inspect "${vol}" >/dev/null 2>&1; then
        echo "run.sh: volume ${vol} 不存在，请先 tools/builder/build.sh compile" >&2
        exit 1
    fi

    echo "run.sh: 取得共享锁（如有 compile 正在进行将等待）…" >&2

    local inner="touch /work/.builder.lock && flock -s /work/.builder.lock bash /scripts/compile_probe.sh /probe/probe.cpp${pass_str}"

    docker run --rm \
        --platform "${platform}" \
        -v "${vol}:/work" \
        -v "${ref}:/ref:ro" \
        -v "${container_dir}:/scripts:ro" \
        -v "${probe_abs}:/probe/probe.cpp:ro" \
        "${image}" \
        bash -c "${inner}"
}

main "$@"