"""只读采样测试进程的累计 CPU 纳秒、常驻内存字节和写盘字节。"""

import ctypes
import os
from pathlib import Path
import sys


# macOS 的 rusage_info_v2 是 16 字节 UUID 后跟 18 个 uint64_t，时间需从 Mach 时钟换算。
def darwin_usage(pid):
    lib = ctypes.CDLL(None, use_errno=True)
    usage = (ctypes.c_uint64 * 20)()
    rate = (ctypes.c_uint32 * 2)()
    if lib.proc_pid_rusage(pid, 2, ctypes.byref(usage)) != 0:
        err = ctypes.get_errno()
        raise OSError(err, os.strerror(err))
    if lib.mach_timebase_info(ctypes.byref(rate)) != 0 or not rate[1]:
        raise RuntimeError("读取 Mach 时钟换算比例失败")
    return (usage[2] + usage[3]) * rate[0] // rate[1], usage[8], usage[19]


# Linux 进程名可能含空格和右括号，从最后一个右括号后读取 stat 的 14、15、24 号字段。
def linux_usage(pid):
    base = Path("/proc") / str(pid)
    fields = (base / "stat").read_text().rsplit(")", 1)[1].split()
    cpu = (int(fields[11]) + int(fields[12])) * 10**9 // os.sysconf("SC_CLK_TCK")
    rss = int(fields[21]) * os.sysconf("SC_PAGE_SIZE")
    io = dict(line.split(": ") for line in (base / "io").read_text().splitlines())
    return cpu, rss, int(io["write_bytes"])


if __name__ == "__main__":
    if len(sys.argv) != 2 or not 0 < len(sys.argv[1]) <= 10 or not sys.argv[1].isascii() or not sys.argv[1].isdigit():
        raise SystemExit("请提供正整数进程号")
    target = int(sys.argv[1])
    if not 0 < target <= 2**31 - 1:
        raise SystemExit("进程号越界")
    if sys.platform == "darwin":
        print(*darwin_usage(target))
    elif sys.platform == "linux":
        print(*linux_usage(target))
    else:
        raise SystemExit("本机资源采样只支持 macOS 和 Linux")
