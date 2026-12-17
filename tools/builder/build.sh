#!/usr/bin/env bash
# 本机入口：构建 builder 镜像、同步参考副本进 volume、编译上游、跑门禁用例 ctest。
# 设计为 macOS bash 3.2 与 Linux bash 5 均可执行。

set -e
set -u
set -o pipefail

BUILDER_LIB_DIR="$(cd "$(dirname "$0")/lib" && pwd)"
ZLM_REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
# shellcheck source=tools/builder/lib/common.sh
. "${BUILDER_LIB_DIR}/common.sh"

CONTAINER_DIR="$(cd "$(dirname "$0")/container" && pwd)"

# 打印 build.sh 子命令说明到 stdout，供缺参或 --help 时使用。
usage() {
    cat <<'EOF'
用法: tools/builder/build.sh <子命令>

子命令:
  image     构建 Docker 镜像 go-zlm-builder:1-amd64（标签随平台）
  sync      把 ZLM_REF_DIR 组装到命名 volume（独占锁）
  compile   在容器内 cmake+ninja 编译上游（独占锁）
  ctest     跑 11 个门禁用例；可选环境变量 ZLM_WRITE_BASELINE=1 写 docs
  clean     删除命名 volume（需确认 ZLM_CLEAN_YES=1）
  shell     进入带 volume 的调试 shell

环境变量:
  ZLM_REF_DIR          参考副本路径
  BUILDER_IMAGE        镜像名，默认 go-zlm-builder:1-amd64（标签随平台）
  ZLM_BUILDER_PLATFORM Docker 平台，默认 linux/amd64（官方版的平台，录金样必须用它）；可设 linux/arm64 做本机排查
  ZLM_BUILD_JOBS       并行度，默认 4
  ZLM_BUILD_SERVER     设为 1 时 ENABLE_SERVER=ON
  ZLM_CLEAN_YES        clean 时设为 1 才执行
EOF
}

# 确保命名 volume 存在。
docker_volume_ensure() {
    local vol="$1"
    if ! docker volume inspect "${vol}" >/dev/null 2>&1; then
        docker volume create "${vol}" >/dev/null
    fi
}

# 独占锁包装：在容器外通过 volume 挂载点加锁需先起辅助容器或在本机用 docker run 挂载。
docker_with_exclusive_lock() {
    local vol_name="$1"
    shift
    local platform
    platform="$(zlm_docker_platform)"
    local image
    image="$(zlm_builder_image)"
    zlm_assert_ref_layout || exit 1
    local ref
    ref="$(zlm_ref_dir)"
    local script_path="$1"
    shift
    docker run --rm \
        --platform "${platform}" \
        -v "${vol_name}:/work" \
        -v "${ref}:/ref:ro" \
        -v "${CONTAINER_DIR}:/scripts:ro" \
        -e "ZLM_BUILD_JOBS=$(zlm_build_jobs)" \
        -e "ZLM_CMAKE_ENABLE_SERVER=$(zlm_cmake_enable_server)" \
        -e "ZLM_REF_FINGERPRINT=$(zlm_ref_fingerprint)" \
        "${image}" \
        bash -c "touch /work/.builder.lock; flock -x /work/.builder.lock bash /scripts/${script_path}"
}

# 按 ZLM_BUILDER_PLATFORM（默认 linux/amd64）构建 go-zlm-builder 镜像，供后续容器内编译上游。
cmd_image() {
    local platform
    platform="$(zlm_docker_platform)"
    local df="${ZLM_REPO_ROOT}/tools/builder/Dockerfile"
    docker build \
        --platform "${platform}" \
        -t "$(zlm_builder_image)" \
        -f "${df}" \
        "${ZLM_REPO_ROOT}/tools/builder"
}

# 在独占锁下把 ZLM_REF_DIR 同步进命名 volume，供 compile 使用。
cmd_sync() {
    local vol
    vol="$(zlm_builder_volume_name)"
    docker_volume_ensure "${vol}"
    docker_with_exclusive_lock "${vol}" "sync_upstream.sh"
}

# 仅当参考副本指纹与 volume 不一致时才 sync，避免每次都全量重编译。
needs_sync() {
    local vol="$1"
    local fp
    fp="$(zlm_ref_fingerprint)"
    local cur
    cur="$(docker run --rm --platform "$(zlm_docker_platform)" \
        -v "${vol}:/work" "$(zlm_builder_image)" \
        cat /work/.ref-fingerprint 2>/dev/null || true)"
    if [ "${cur}" != "${fp}" ]; then
        return 0
    fi
    return 1
}

# 必要时先 sync，再在容器内 cmake+ninja 编译上游并导出探针链接脚本。
cmd_compile() {
    local vol
    vol="$(zlm_builder_volume_name)"
    docker_volume_ensure "${vol}"
    if needs_sync "${vol}"; then
        docker_with_exclusive_lock "${vol}" "sync_upstream.sh"
    fi
    docker_with_exclusive_lock "${vol}" "compile_upstream.sh"
}

# 在 volume 构建树上跑上游门禁用例 ctest，可选把摘要写入 docs 基线。
cmd_ctest() {
    local vol
    vol="$(zlm_builder_volume_name)"
    docker_volume_ensure "${vol}"
    mkdir -p "${ZLM_REPO_ROOT}/tmp/builder"
    local out_file="${ZLM_REPO_ROOT}/tmp/builder/ctest.out"
    local rc=0
    docker_with_exclusive_lock "${vol}" "run_ctest_gating.sh" 2>&1 | tee "${out_file}" || rc=$?
    if [ "${ZLM_WRITE_BASELINE:-0}" = "1" ]; then
        "${ZLM_REPO_ROOT}/tools/builder/write_baseline.sh" "${out_file}"
    fi
    return "${rc}"
}

# 删除命名 volume；必须显式 ZLM_CLEAN_YES=1，避免误删编译缓存。
cmd_clean() {
    if [ "${ZLM_CLEAN_YES:-0}" != "1" ]; then
        echo "拒绝 clean：请设置 ZLM_CLEAN_YES=1 确认删除 volume" >&2
        exit 1
    fi
    local vol
    vol="$(zlm_builder_volume_name)"
    docker volume rm "${vol}" 2>/dev/null || true
}

# 挂载 volume 与参考副本进入交互 shell，便于在容器内排查构建问题。
cmd_shell() {
    local vol
    vol="$(zlm_builder_volume_name)"
    docker_volume_ensure "${vol}"
    local platform
    platform="$(zlm_docker_platform)"
    local image
    image="$(zlm_builder_image)"
    zlm_assert_ref_layout || exit 1
    local ref
    ref="$(zlm_ref_dir)"
    docker run --rm -it \
        --platform "${platform}" \
        -v "${vol}:/work" \
        -v "${ref}:/ref:ro" \
        -v "${CONTAINER_DIR}:/scripts:ro" \
        -e "ZLM_BUILD_JOBS=$(zlm_build_jobs)" \
        "${image}" \
        bash
}

# 解析第一个参数为子命令并分发到对应实现。
main() {
    local sub="${1:-}"
    if [ -z "${sub}" ]; then
        usage
        exit 1
    fi
    shift
    case "${sub}" in
        image)   cmd_image "$@" ;;
        sync)    cmd_sync "$@" ;;
        compile) cmd_compile "$@" ;;
        ctest)   cmd_ctest "$@" ;;
        clean)   cmd_clean "$@" ;;
        shell)   cmd_shell "$@" ;;
        -h|--help|help) usage ;;
        *)
            echo "未知子命令: ${sub}" >&2
            usage
            exit 1
            ;;
    esac
}

main "$@"