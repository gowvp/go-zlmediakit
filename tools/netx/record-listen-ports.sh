#!/usr/bin/env bash
# 用官方版镜像录制「默认配置下空闲时监听的端口集合」：启动官方 MediaServer，读容器里的
# /proc/net/{tcp,tcp6,udp,udp6}，取出处于监听状态的端口，去重排序后写入
# testdata/golden/net/listen_ports.json。连录 3 次，必须一致才写入。
#
# 用法：tools/netx/record-listen-ports.sh
# 依赖：docker、python3；镜像引用与 conformance/harness/constants.go 的 oracleImageAMD64 保持一致。

set -e
set -u

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
IMAGE="zlmediakit/zlmediakit@sha256:cc867b9458a4aec8e2d33ea0cbea74bdfc5ed68b96edf9d502fdd5fc6c902828"
PLATFORM="linux/amd64"
OUT="${ROOT}/testdata/golden/net/listen_ports.json"
NAME="zlm-record-ports-$$"
RUNS=3
# 官方版启动后等端口都监听好的最长时间（秒）：每秒读一次，端口集合连续两次读取相同就认为稳定。
WAIT_MAX=40

tmp="$(mktemp -d)"
cleanup() {
    docker rm -f "${NAME}" >/dev/null 2>&1 || true
    rm -rf "${tmp}"
}
trap cleanup EXIT

# parse.py 把 /proc/net 的原始输出整理成排序后的 JSON：tcp 端口、udp 端口、双栈（[::] 通配）端口。
cat > "${tmp}/parse.py" <<'PY'
import json
import sys

proto = None
tcp, udp, dual = set(), set(), set()
for line in sys.stdin:
    line = line.strip()
    if line.startswith("=="):
        proto = line.split()[1]
        continue
    if not line:
        continue
    addr, state = line.split()
    host, port = addr.split(":")
    port = int(port, 16)
    # tcp 监听状态是 0A；udp 已绑定状态是 07。
    if proto.startswith("tcp") and state == "0A":
        tcp.add(port)
        if proto == "tcp6" and set(host) == {"0"}:
            dual.add(("tcp", port))
    elif proto.startswith("udp") and state == "07":
        udp.add(port)
        if proto == "udp6" and set(host) == {"0"}:
            dual.add(("udp", port))
out = {
    "tcp": sorted(tcp),
    "udp": sorted(udp),
    "dual_stack": [{"proto": p, "port": n} for p, n in sorted(dual)],
}
print(json.dumps(out, sort_keys=True))
PY

# ports.py 从容器里的 config.ini 取出决定监听端口的配置项（官方镜像自带的 config.ini 把 rtsp.sslport、
# rtmp.sslport、shell.port 设成了 0，和不带配置文件时的代码内默认值不同，所以必须把输入一起录下来）。
cat > "${tmp}/ports.py" <<'PY'
import configparser
import json
import sys

KEYS = [
    "general.listen_ip", "http.port", "http.sslport", "rtsp.port", "rtsp.sslport",
    "rtmp.port", "rtmp.sslport", "shell.port", "rtp_proxy.port", "rtc.port",
    "rtc.tcpPort", "rtc.signalingPort", "rtc.signalingSslPort", "rtc.icePort",
    "rtc.iceTcpPort", "srt.port",
]
cp = configparser.RawConfigParser(strict=False, interpolation=None)
cp.optionxform = str
cp.read(sys.argv[1], encoding="utf-8")
out = {}
for k in KEYS:
    sec, name = k.split(".", 1)
    out[k] = cp.get(sec, name)
print(json.dumps(out, sort_keys=True))
PY

# readPorts 读取容器内的监听端口，结果写到 $1。
readPorts() {
    docker exec "${NAME}" sh -c 'for f in tcp tcp6 udp udp6; do echo "== $f"; awk "NR>1{print \$2, \$4}" /proc/net/$f; done' \
        | python3 "${tmp}/parse.py" > "$1"
}

for i in $(seq 1 "${RUNS}"); do
    docker rm -f "${NAME}" >/dev/null 2>&1 || true
    docker run -d --name "${NAME}" --platform "${PLATFORM}" "${IMAGE}" >/dev/null
    prev=""
    for _ in $(seq 1 "${WAIT_MAX}"); do
        sleep 1
        readPorts "${tmp}/cur.json" 2>/dev/null || continue
        cur="$(cat "${tmp}/cur.json")"
        if [ "${cur}" = "${prev}" ] && [ "${cur}" != '{"dual_stack": [], "tcp": [], "udp": []}' ]; then break; fi
        prev="${cur}"
    done
    cp "${tmp}/cur.json" "${tmp}/run${i}.json"
    docker exec "${NAME}" cat /opt/media/conf/config.ini > "${tmp}/config${i}.ini"
    echo "record-listen-ports.sh: 第 ${i} 次：$(cat "${tmp}/run${i}.json")" >&2
done
for i in $(seq 2 "${RUNS}"); do
    cmp "${tmp}/run1.json" "${tmp}/run${i}.json" && python3 "${tmp}/ports.py" "${tmp}/config1.ini" > "${tmp}/cfg1.json" \
        && python3 "${tmp}/ports.py" "${tmp}/config${i}.ini" > "${tmp}/cfg${i}.json" && cmp "${tmp}/cfg1.json" "${tmp}/cfg${i}.json" || {
        echo "record-listen-ports.sh: 三次录制不一致" >&2
        exit 1
    }
done

cat > "${tmp}/emit.py" <<'PY'
import json
import sys

d = json.load(open(sys.argv[1]))
d["config"] = json.load(open(sys.argv[3]))
d["probe"] = "tools/netx/record-listen-ports.sh"
d["note"] = "官方默认配置下空闲时的监听端口集合；udp 的每个端口在官方版里有多个 SO_REUSEPORT 套接字（每个事件线程一个），这里去重。"
with open(sys.argv[2], "w") as f:
    f.write(json.dumps(d, sort_keys=True, indent=2, ensure_ascii=False) + "\n")
PY
mkdir -p "$(dirname "${OUT}")"
python3 "${tmp}/emit.py" "${tmp}/run1.json" "${OUT}" "${tmp}/cfg1.json"
echo "record-listen-ports.sh: 已写入 ${OUT}" >&2
