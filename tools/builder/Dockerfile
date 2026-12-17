# go-zlm 上游编译环境：与 ZLMediaKit 根目录 dockerfile 的 build 阶段同为 ubuntu:24.04。
# 用途是 repeatable 地编译探针依赖和门禁用例，不打包 MediaServer 运行时。

FROM ubuntu:24.04

ENV DEBIAN_FRONTEND=noninteractive
ENV TZ=UTC

RUN apt-get update && \
    apt-get install -y --no-install-recommends \
        build-essential \
        ca-certificates \
        cmake \
        curl \
        git \
        libavcodec-dev \
        libavfilter-dev \
        libavformat-dev \
        libavutil-dev \
        libswresample-dev \
        libswscale-dev \
        libsrtp2-dev \
        libssl-dev \
        libusrsctp-dev \
        ninja-build \
        pkg-config \
        python3 \
        wget \
        zlib1g-dev && \
    apt-get autoremove -y && \
    apt-get clean -y && \
    rm -rf /var/lib/apt/lists/*

# 容器内脚本由 build.sh 挂载，不在镜像里 bake 业务逻辑，方便改脚本不必重建镜像。
WORKDIR /work