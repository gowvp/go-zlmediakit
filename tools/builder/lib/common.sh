# 供 build.sh、run.sh 共用的 bash 3.2 兼容助手（不能用关联数组、mapfile、${var,,}）。
# 职责：解析路径、架构后缀、Docker 参数，避免每个脚本重复写一套默认值。

# 推断仓库根目录；BUILDER_LIB_DIR 由 sourcing 脚本设置。
zlm_repo_root() {
    if [ -n "${ZLM_REPO_ROOT:-}" ]; then
        echo "${ZLM_REPO_ROOT}"
        return
    fi
    local here
    here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
    echo "$(cd "${here}/../../.." && pwd)"
}

# Docker 平台字符串，默认 linux/amd64，可用 ZLM_BUILDER_PLATFORM 覆盖。
# 官方版（oracle）是 linux/amd64 镜像，探针要编译上游代码并运行来得到金样，必须在同一种 CPU 架构上，
# 否则由平台决定的行为会让金样和官方版不一致：char 在 arm64 上默认无符号、amd64 上有符号；
# 把负的 double 转成 uint64_t，arm64 得到 0，amd64 得到接近 2 的 64 次方的数（SmoothTicker 的读数因此不同）。
# 在 Apple 芯片的机器上这个平台由 Docker 转译运行，编译比原生慢；想在本机 CPU 上原生排查问题时可以设成
# linux/arm64，但那样录出来的金样不能提交。
zlm_docker_platform() {
    echo "${ZLM_BUILDER_PLATFORM:-linux/amd64}"
}

# 把 Docker 平台收成 volume 名与镜像标签用的 arm64 / amd64 后缀，避免混架构复用同一块 volume 或同一个镜像标签。
zlm_builder_arch_suffix() {
    local platform
    platform="$(zlm_docker_platform)"
    case "${platform}" in
        linux/amd64) echo "amd64" ;;
        linux/arm64) echo "arm64" ;;
        *)
            echo "go-zlm-builder: 不支持的平台: ${platform}（只支持 linux/amd64、linux/arm64）" >&2
            return 1
            ;;
    esac
}

# 参考副本目录，可用 ZLM_REF_DIR 覆盖。
zlm_ref_dir() {
    if [ -n "${ZLM_REF_DIR:-}" ]; then
        echo "${ZLM_REF_DIR}"
        return
    fi
    echo "$(zlm_repo_root)/../go-zlmediakit-ref"
}

# 命名 volume 全名，带架构后缀供多机共享 Docker 时不串缓存。
zlm_builder_volume_name() {
    local arch
    arch="$(zlm_builder_arch_suffix)" || return 1
    echo "go-zlm-builder-work-${arch}"
}

# 默认并行编译任务数；8GB Docker 下先用 4，OOM 时由调用方改 ZLM_BUILD_JOBS。
zlm_build_jobs() {
    if [ -n "${ZLM_BUILD_JOBS:-}" ]; then
        echo "${ZLM_BUILD_JOBS}"
        return
    fi
    echo "4"
}

# 镜像标签，默认带架构后缀（go-zlm-builder:1-amd64），允许 CI 用 BUILDER_IMAGE 覆盖。
zlm_builder_image() {
    local arch
    arch="$(zlm_builder_arch_suffix)" || return 1
    echo "${BUILDER_IMAGE:-go-zlm-builder:1-${arch}}"
}

# 是否在 cmake 里打开 ENABLE_SERVER，默认关以缩短全量编译。
zlm_cmake_enable_server() {
    if [ "${ZLM_BUILD_SERVER:-0}" = "1" ]; then
        echo "ON"
    else
        echo "OFF"
    fi
}

# 检查参考副本四个目录都在，避免挂错路径。
zlm_assert_ref_layout() {
    local ref
    ref="$(zlm_ref_dir)"
    local name
    for name in ZLMediaKit ZLToolKit jsoncpp media-server; do
        if [ ! -d "${ref}/${name}" ]; then
            echo "go-zlm-builder: 参考副本缺少目录: ${ref}/${name}" >&2
            return 1
        fi
    done
}

# 计算四个锁定仓库的 HEAD，用于判断 volume 里的树是否过期。
zlm_ref_fingerprint() {
    local ref
    ref="$(zlm_ref_dir)"
    local repo
    for repo in ZLMediaKit ZLToolKit jsoncpp media-server; do
        git -C "${ref}/${repo}" rev-parse HEAD 2>/dev/null || echo "unknown"
    done | tr '\n' '|'
}