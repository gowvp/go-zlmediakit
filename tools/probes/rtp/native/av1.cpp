// 网络解码器会先过滤非法长度，直接将原始 OBU 交给官方编码器才能独立比较打包行为。
#include "ext-codec/AV1Rtp.h"
#include <Util/logger.h>
#include <json/json.h>
#include <iostream>
#include <memory>
#include <string>

using namespace mediakit;

namespace {
class NullChannel final : public toolkit::LogChannel {
public:
    // 独立的空通道阻止日志混入探针输出。
    NullChannel() : toolkit::LogChannel("null") {}
    // 不输出调试记录，金样只保存确定的编码结果。
    void write(const toolkit::Logger &, const toolkit::LogContextPtr &) override {}
};

// 将帧或包逐字节编码，避免 JSON 将二进制内容当作文本。
std::string hex(const char *data, size_t size) {
    const char digits[] = "0123456789abcdef";
    std::string result;
    for (size_t i = 0; i < size; ++i) {
        auto b = static_cast<unsigned char>(data[i]);
        result += digits[b >> 4];
        result += digits[b & 15];
    }
    return result;
}

struct Capture final : toolkit::RingDelegate<RtpPacket::Ptr> {
    Json::Value packets{Json::arrayValue};

    // 记录完整 RTP 报文，连同序号、时间戳、PT 和 marker 逐字节比较。
    void onWrite(RtpPacket::Ptr p, bool) override {
        packets.append(hex(reinterpret_cast<const char *>(p->getHeader()),
                           RtpPacket::kRtpHeaderSize + p->getPayloadSize()));
    }
};

// 用同样的首包序号和时间戳编码每个时间单元，避免不同用例之间相互影响。
void add(Json::Value &cases, const char *name, std::string frame, std::string next) {
    Json::Value c;
    c["name"] = name;
    c["input"]["frame_hex"] = hex(frame.data(), frame.size());
    auto ring = std::make_shared<RtpRing::RingType>();
    auto capture = std::make_shared<Capture>();
    ring->setDelegate(capture);
    AV1RtpEncoder enc;
    enc.setRtpInfo(1234, 200, 90000, 96);
    enc.setRtpRing(ring);
    enc.inputFrame(std::make_shared<FrameFromPtr>(CodecAV1, &frame[0], frame.size(), 40));
    c["expect"]["packets_hex"] = capture->packets;
    // 继续使用同一编码器，记录下一帧的报文，避免忽略错误后序号或状态异常。
    c["input"]["next_hex"] = hex(next.data(), next.size());
    capture->packets = Json::Value(Json::arrayValue);
    enc.inputFrame(std::make_shared<FrameFromPtr>(CodecAV1, &next[0], next.size(), 80));
    c["expect"]["next_packets_hex"] = capture->packets;
    cases.append(c);
}

// 素材取自 ext-libaom-av1.ivf 第 44 字节后的完整首帧，包含时间分隔符。
constexpr char sample[] =
    "\x12\x00\x0a\x0a\x00\x00\x00\x03\x2d\xff\xcf\xff\x98\x04\x32\x8e\x04\x14\x00\x28\x00\x01\x0c\x23"
    "\x05\x00\x8e\x04\xd5\x09\xa8\xda\x34\xf4\xd4\x07\x86\x5f\xca\x59\x90\xf1\x2f\xe4\x04\x25\x7c\x7d"
    "\xc0\x9c\x82\xac\xb9\x29\x10\x1e\x27\xe8\xd6\x41\x73\x8a\xd8\x9e\x66\x83\x21\x93\x46\x4d\x67\x26"
    "\xeb\xb2\xda\xbb\x12\x3a\x73\xb4\xe7\x84\x58\x9d\xa0\x9c\xfd\xb0\x59\x43\x75\x60\xb4\xca\x68\xe9"
    "\xbe\x02\xe5\x02\xe9\xd8\x5d\x0a\x85\x68\xf0\xdb\xf5\xce\x7d\x19\x3f\xe2\x0b\xc7\x90\x58\x30\x20"
    "\x82\x5a\x52\xd4\xf7\x30\x70\x60\x65\x59\x3d\xba\xe7\xde\x88\x9f\x1c\x5f\xb9\x03\xc7\x85\x98\x57"
    "\x3a\xf0\x10\x10\xae\x8e\x03\x48\x16\x7e\xaa\x41\xed\x4c\xa5\x48\xbf\x7e\x25\xf8\xed\xa5\xe0\xbb"
    "\x3a\xea\x16\xb1\xd0\xf6\xd6\x01\x53\x95\x6e\xfb\x97\xcc\xba\x71\x95\x89\x83\x7b\x97\x7a\xe2\xf6"
    "\x6f\xdc\x4c\x84\xe7\xd2\x37\x02\xc4\xab\x2b\xc5\x10\x6b\xbc\x9a\x4d\x1b\x73\x27\x21\x5b\x9d\xdb"
    "\xf5\xc3\xac\x22\xce\xb2\x0a\xe9\x25\x1b\x14\x07\xd2\x80\x2e\x7c\x5a\x27\x4e\x80\x38\xde\x2e\x4b"
    "\xa0\xca\xce\x47\xcc\xe5\x51\x82\xeb\x0c\xe6\xaa\xc2\x97\x8d\x66\xc6\x1c\xa8\xb2\xbf\x96\x3c\xf5"
    "\xf4\x75\x90\xb4\x0c\x58\x02\xea\x8f\xb5\x2d\xd3\x61\xd4\xef\x61\xe3\x92\x51\xff\x46\x68\x9b\x48"
    "\xfa\x71\xa4\x54\x1d\x77\x35\x56\x43\x40\x0a\xfa\x7b\x1e\xb9\x12\xbf\x3f\xc4\x64\x34\xe9\x9e\x11"
    "\x57\x9f\x6f\x6d\x3b\x88\xa8\x91\x61\x68\x18\x82\x02\x9b\x58\x25\xfe\xd8\x66\x55\x66\xde\x3f\x9c"
    "\xc6\x4e\x33\xd0\x1a\xd6\xac\x5e\x6e\x7f\xe5\xfc\xb2\x10\xe3\x41\x75\xeb\xdc\xeb\xbf\xd5\x5e\x1d"
    "\xf8\xe3\xca\xef\x17\x83\x2b\x66\xee\x5a\xe4\x0d\x5e\x86\x16\x43\x88\xab\x1f\x9b\xc3\x6a\x55\x82"
    "\x97\x45\x48\xc5\x56\xc2\x49\x10\xf2\x51\x8a\x29\xcf\x2a\x4c\xd8\x6b\xb2\x84\xe5\xb9\x55\x03\xdf"
    "\xa6\x27\x3d\xbd\xbb\x7c\x70\xee\x68\xd2\x3e\x5e\x35\x29\x88\x50\xde\x6d\x5a\x6f\xaf\x61\x8b\xa2"
    "\x34\x23\xe3\x5d\x1c\x49\x40\x54\xb4\x98\x39\xa1\xef\x80\x0b\xe2\x4d\x3d\xde\x86\x60\xc6\x9d\xa2"
    "\x1a\xa5\x01\xf5\xfa\xff\x8f\x98\x6a\xf4\x63\x90\x33\x42\x61\x6a\x60\x8a\x8b\x23\xc0\xef\x04\x37"
    "\x11\x3f\xf7\x2c\xc8\x0b\xfa\xb2\xa3\xec\x12\xd7\x46\xc3\xc8\x55\x8d\x24\x61\x7d\xd4\x12\x88\xce"
    "\x49\x85\xda\x10\xfe\x8d\xad\x80\xaa\xb5\x52\x10\x05\x2e\x27\xfa\x2a\x5b\x51\xf4\xf4\x41\x64\xb2"
    "\xe9\xe9\xd4\xbc\x16\x44\xb1\xb1\xd3\x81\x9d\x49\xf9\xa3\x37"
    ;
}

// 只改变序列头 OBU 的长度编码，其他 OBU 字节不变。
int main() {
    toolkit::Logger::Instance().add(std::make_shared<NullChannel>());
    const std::string frame(sample, sizeof(sample) - 1);
    Json::Value root;
    root["probe"] = "rtp/av1";
    root["upstream"] = "ZLMediaKit/ext-codec/AV1Rtp.cpp";
    auto &cases = root["cases"];
    add(cases, "original", frame, frame);
    for (int n : {7, 8, 9, 10}) {
        std::string leb(n, static_cast<char>(0x80));
        leb[0] = static_cast<char>(0x8a);
        leb[n-1] = 0;
        auto name = "raw" + std::to_string(n);
        add(cases, name.c_str(), frame.substr(0, 3) + leb + frame.substr(4), frame);
    }
    // 终止位缺失和长度超过剩余帧的情形，都不应该保留半帧数据。
    const auto header = frame.substr(0, 3);
    add(cases, "rawEmpty", header, frame);
    add(cases, "rawShort", header + std::string(8, static_cast<char>(0x80)), frame);
    add(cases, "rawMax", header + std::string(7, static_cast<char>(0xff)) + "\x7f" + frame.substr(4), frame);
    Json::StreamWriterBuilder writer;
    writer["indentation"] = "";
    std::cout << Json::writeString(writer, root) << '\n';
}
