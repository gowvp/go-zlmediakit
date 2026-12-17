#!/usr/bin/env bash
# 连续运行探针三次，输出逐字节一致时写入金样；失败或不稳定时不写目标文件。
# 兼容 macOS 自带 bash 3.2（不用 mapfile、关联数组、${var,,}）。

set -e
set -u

PROBES_DIR="$(cd "$(dirname "$0")" && pwd)"
ZLM_REPO_ROOT="$(cd "${PROBES_DIR}/../.." && pwd)"
RUN_SH="${PROBES_DIR}/run.sh"

# probeRunCount 连续校验稳定性的运行次数，与 AGENTS.md 第 5 节「金样连录 3 次一致」对应。
probeRunCount=3

# tmp_dir 存放三次探针 stdout；staging_golden 是写入目标目录前的暂存金样路径。
tmp_dir=""
staging_golden=""

# usage 打印 record.sh 用法到 stderr。
usage() {
    echo "用法: tools/probes/record.sh <模块> <组> [-- 探针参数...]" >&2
    echo "  探针: tools/probes/<模块>/native/<组>.cpp" >&2
    echo "  金样: testdata/golden/probes/<模块>_<组>.json（可用 ZLM_GOLDEN_OUT 覆盖）" >&2
}

# isValidProbeSegment 判断名称是否符合 ^[a-z][a-z0-9_]*$，防止参数逃出 tools/probes。
isValidProbeSegment() {
    local name="$1"
    [[ "${name}" =~ ^[a-z][a-z0-9_]*$ ]]
}

# validateModuleAndGroup 校验模块名与组名，非法时打印用法并以非零退出。
validateModuleAndGroup() {
    local module="$1"
    local group="$2"
    if ! isValidProbeSegment "${module}"; then
        echo "record.sh: 无效的模块名: ${module}" >&2
        usage
        exit 1
    fi
    if ! isValidProbeSegment "${group}"; then
        echo "record.sh: 无效的组名: ${group}" >&2
        usage
        exit 1
    fi
}

# cleanupRecordTemps 删除运行期临时目录与未成功落地的金样暂存文件。
cleanupRecordTemps() {
    if [ -n "${staging_golden}" ] && [ -e "${staging_golden}" ]; then
        rm -f "${staging_golden}" || true
    fi
    if [ -n "${tmp_dir}" ] && [ -d "${tmp_dir}" ]; then
        rm -rf "${tmp_dir}" || true
    fi
}

# probeSourcePath 根据模块名与组名拼接探针源码路径。
probeSourcePath() {
    local module="$1"
    local group="$2"
    echo "${ZLM_REPO_ROOT}/tools/probes/${module}/native/${group}.cpp"
}

# goldenOutputPath 返回金样写入路径；ZLM_GOLDEN_OUT 非空时优先使用。
goldenOutputPath() {
    local module="$1"
    local group="$2"
    if [ -n "${ZLM_GOLDEN_OUT:-}" ]; then
        echo "${ZLM_GOLDEN_OUT}"
        return
    fi
    echo "${ZLM_REPO_ROOT}/testdata/golden/probes/${module}_${group}.json"
}

# runProbeOnce 调用 run.sh 运行探针并把 stdout 写入指定文件；失败时保留 run.sh 的退出码。
runProbeOnce() {
    local probe_cpp="$1"
    local out_file="$2"
    shift 2
    "${RUN_SH}" "${probe_cpp}" -- "$@" > "${out_file}"
}

# validateProbeOutput 检查探针 stdout 非空且以换行结尾。
validateProbeOutput() {
    local out_file="$1"
    if [ ! -s "${out_file}" ]; then
        echo "record.sh: 探针输出为空，不写入金样" >&2
        return 1
    fi
    local last_byte
    last_byte="$(tail -c 1 "${out_file}" | od -An -tx1 | tr -d ' \n')"
    if [ "${last_byte}" != "0a" ]; then
        echo "record.sh: 探针输出末尾缺少换行（0x0a），不写入金样" >&2
        return 1
    fi
    return 0
}

# firstDiffOffset 比较两个文件，打印首个不同字节的偏移（无差异返回空并成功退出）。
firstDiffOffset() {
    local a="$1"
    local b="$2"
    if cmp -s "${a}" "${b}"; then
        return 0
    fi
    local cmp_line
    cmp_line="$(cmp -l "${a}" "${b}" 2>/dev/null | head -n 1 || true)"
    if [ -n "${cmp_line}" ]; then
        local pos
        pos="$(echo "${cmp_line}" | awk '{print $1}')"
        echo $((pos - 1))
        return 1
    fi
    local len_a len_b
    len_a="$(wc -c < "${a}" | tr -d ' ')"
    len_b="$(wc -c < "${b}" | tr -d ' ')"
    if [ "${len_a}" -lt "${len_b}" ]; then
        echo "${len_a}"
    else
        echo "${len_b}"
    fi
    return 1
}

# reportThreeWayMismatch 三次输出不一致时打印各次长度与两两首次差异位置。
reportThreeWayMismatch() {
    local f1="$1"
    local f2="$2"
    local f3="$3"
    local l1 l2 l3 off
    l1="$(wc -c < "${f1}" | tr -d ' ')"
    l2="$(wc -c < "${f2}" | tr -d ' ')"
    l3="$(wc -c < "${f3}" | tr -d ' ')"
    echo "record.sh: 三次探针输出不一致，不写入金样" >&2
    echo "record.sh: 第 1 次字节数: ${l1}" >&2
    echo "record.sh: 第 2 次字节数: ${l2}" >&2
    echo "record.sh: 第 3 次字节数: ${l3}" >&2
    if ! cmp -s "${f1}" "${f2}"; then
        off="$(firstDiffOffset "${f1}" "${f2}" || true)"
        echo "record.sh: 第 1 次与第 2 次首次差异偏移: ${off}" >&2
    fi
    if ! cmp -s "${f1}" "${f3}"; then
        off="$(firstDiffOffset "${f1}" "${f3}" || true)"
        echo "record.sh: 第 1 次与第 3 次首次差异偏移: ${off}" >&2
    fi
    if ! cmp -s "${f2}" "${f3}"; then
        off="$(firstDiffOffset "${f2}" "${f3}" || true)"
        echo "record.sh: 第 2 次与第 3 次首次差异偏移: ${off}" >&2
    fi
}

# atomicWriteGolden 在目标目录创建暂存文件，校验通过后同目录 rename 到目标路径。
atomicWriteGolden() {
    local src="$1"
    local dest="$2"
    local dest_dir
    dest_dir="$(dirname "${dest}")"
    mkdir -p "${dest_dir}"
    staging_golden="$(mktemp "${dest}.XXXXXX")"
    cp "${src}" "${staging_golden}"
    # mktemp 创建的暂存文件权限固定为 0600，与仓库金样 0644 不一致，rename 前显式设为 0644。
    chmod 0644 "${staging_golden}"
    mv -f "${staging_golden}" "${dest}"
    staging_golden=""
}

# main 解析参数、连录三次、校验一致后写入金样。
main() {
    if [ $# -lt 2 ]; then
        usage
        exit 1
    fi

    local module="$1"
    local group="$2"
    shift 2

    validateModuleAndGroup "${module}" "${group}"

    local pass_args=()
    if [ "${1:-}" = "--" ]; then
        shift
        while [ $# -gt 0 ]; do
            pass_args+=("$1")
            shift
        done
    fi

    local probe_cpp
    probe_cpp="$(probeSourcePath "${module}" "${group}")"
    if [ ! -f "${probe_cpp}" ]; then
        echo "record.sh: 找不到探针: ${probe_cpp}" >&2
        exit 1
    fi

    local dest
    dest="$(goldenOutputPath "${module}" "${group}")"

    tmp_dir="$(mktemp -d "${TMPDIR:-/tmp}/zlm-record.XXXXXX")"
    trap cleanupRecordTemps EXIT

    local out1="${tmp_dir}/out1"
    local out2="${tmp_dir}/out2"
    local out3="${tmp_dir}/out3"

    echo "record.sh: 探针 ${probe_cpp}" >&2
    echo "record.sh: 目标 ${dest}" >&2
    echo "record.sh: 连续运行 ${probeRunCount} 次…" >&2

    local i=1
    while [ "${i}" -le "${probeRunCount}" ]; do
        local out_file="${tmp_dir}/out${i}"
        if [ ${#pass_args[@]} -gt 0 ]; then
            if ! runProbeOnce "${probe_cpp}" "${out_file}" "${pass_args[@]}"; then
                echo "record.sh: 第 ${i} 次探针运行失败（非零退出），不写入金样" >&2
                exit 1
            fi
        elif ! runProbeOnce "${probe_cpp}" "${out_file}"; then
            echo "record.sh: 第 ${i} 次探针运行失败（非零退出），不写入金样" >&2
            exit 1
        fi
        if ! validateProbeOutput "${out_file}"; then
            exit 1
        fi
        i=$((i + 1))
    done

    if ! cmp -s "${out1}" "${out2}" || ! cmp -s "${out1}" "${out3}"; then
        reportThreeWayMismatch "${out1}" "${out2}" "${out3}"
        exit 1
    fi

    atomicWriteGolden "${out1}" "${dest}"
    trap - EXIT
    rm -rf "${tmp_dir}"
    tmp_dir=""

    echo "record.sh: 已写入 ${dest}" >&2
}

main "$@"