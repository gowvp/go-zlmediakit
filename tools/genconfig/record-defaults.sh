#!/usr/bin/env bash
# 用官方版镜像录制「全部配置键的默认值」：让 MediaServer 读一个不存在的配置文件，
# 它会把内存里全部已注册的键（184 个）连同默认值写到这个路径。录 3 次，
# 把两个每次都随机的值（api.secret、general.mediaServerId）替换成固定占位后必须逐字节一致，
# 才写入 testdata/golden/config/defaults.ini。
#
# 用法：tools/genconfig/record-defaults.sh
# 依赖：docker；镜像引用与 conformance/harness/constants.go 的 oracleImageAMD64 保持一致。

set -e
set -u

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
IMAGE="zlmediakit/zlmediakit@sha256:cc867b9458a4aec8e2d33ea0cbea74bdfc5ed68b96edf9d502fdd5fc6c902828"
PLATFORM="linux/amd64"
OUT="${ROOT}/testdata/golden/config/defaults.ini"
# 官方版 WebApi.cpp 里 api.secret 的固定默认值。
DEFAULT_SECRET="035c73f7-bb6b-4889-a715-d9eb2d1925cc"
runs=3

tmp="$(mktemp -d)"
trap 'rm -rf "${tmp}"' EXIT

# recordOnce 跑一次官方版并把规范化后的默认配置写到 $1。
recordOnce() {
    docker run --rm --platform "${PLATFORM}" --entrypoint sh "${IMAGE}" -c \
        'cd /opt/media/bin && (timeout 6 ./MediaServer -c /tmp/none.ini >/tmp/out.log 2>&1; true); cat /tmp/none.ini' \
        | perl -pe "s/^secret=.*?(\r?)\$/secret=${DEFAULT_SECRET}\$1/; s/^mediaServerId=.*?(\r?)\$/mediaServerId=\$1/" \
        > "$1"
}

for i in $(seq 1 "${runs}"); do
    recordOnce "${tmp}/run${i}.ini"
    echo "record-defaults.sh: 第 ${i} 次录制完成，$(grep -c '=' "${tmp}/run${i}.ini") 个键" >&2
done
for i in $(seq 2 "${runs}"); do
    cmp "${tmp}/run1.ini" "${tmp}/run${i}.ini" || { echo "record-defaults.sh: 三次录制不一致" >&2; exit 1; }
done
mkdir -p "$(dirname "${OUT}")"
cp "${tmp}/run1.ini" "${OUT}"
echo "record-defaults.sh: 已写入 ${OUT}" >&2
