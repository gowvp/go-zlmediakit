#!/usr/bin/env bash
# 在 builder 容器内执行：把只读挂载的 /ref 组装进 volume 的 /work。
# 不改动宿主机参考副本；3rdpart 子目录用独立仓库副本覆盖空占位。

set -e
set -u

WORK_ROOT="${WORK_ROOT:-/work}"
REF_ROOT="${REF_ROOT:-/ref}"

# 用 rsync 或 cp -a 同步；容器镜像未装 rsync，用 cp。
sync_tree() {
    local src="$1"
    local dst="$2"
    if [ -d "${dst}" ]; then
        find "${dst}" -mindepth 1 -maxdepth 1 -exec rm -rf {} + 2>/dev/null || true
    fi
    mkdir -p "${dst}"
    cp -a "${src}/." "${dst}/"
}

# 把只读 /ref 里的 ZLMediaKit 与三份 3rdpart 仓库组装进 volume 并写入同步指纹。
main() {
    if [ ! -d "${REF_ROOT}/ZLMediaKit" ]; then
        echo "sync_upstream: /ref/ZLMediaKit 不存在" >&2
        exit 1
    fi

    mkdir -p "${WORK_ROOT}"
    sync_tree "${REF_ROOT}/ZLMediaKit" "${WORK_ROOT}/ZLMediaKit"

    mkdir -p "${WORK_ROOT}/ZLMediaKit/3rdpart"
    rm -rf \
        "${WORK_ROOT}/ZLMediaKit/3rdpart/jsoncpp" \
        "${WORK_ROOT}/ZLMediaKit/3rdpart/media-server" \
        "${WORK_ROOT}/ZLMediaKit/3rdpart/ZLToolKit"
    cp -a "${REF_ROOT}/jsoncpp" "${WORK_ROOT}/ZLMediaKit/3rdpart/jsoncpp"
    cp -a "${REF_ROOT}/media-server" "${WORK_ROOT}/ZLMediaKit/3rdpart/media-server"
    cp -a "${REF_ROOT}/ZLToolKit" "${WORK_ROOT}/ZLMediaKit/3rdpart/ZLToolKit"

    # 记录指纹，供 compile 判断是否需要 reconfigure。
    if [ -n "${ZLM_REF_FINGERPRINT:-}" ]; then
        printf '%s' "${ZLM_REF_FINGERPRINT}" > "${WORK_ROOT}/.ref-fingerprint"
    fi
    date -u +"%Y-%m-%dT%H:%M:%SZ" > "${WORK_ROOT}/.synced-at"
    echo "sync_upstream: 完成 -> ${WORK_ROOT}/ZLMediaKit"
}

main "$@"