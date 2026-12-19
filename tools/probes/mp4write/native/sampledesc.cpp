/*
 * ZLM-93 MP4 样本描述探针：调用上游 getMovIdByCodec 和 libmov 的 mov_writer，
 * 在内存里写出只有一个轨道的 MP4，取出 stsd 盒子载荷（不含盒子头）作为金样。
 *
 * codec_map 用例：
 *   input：{"codec_id": 整数}
 *   expect：{"mov_id": getMovIdByCodec 的返回值}
 * cases 用例：
 *   input：{"codec_id", "kind": "video"|"audio", "width", "height", "channels",
 *           "sample_bits", "sample_rate", "extra_hex"}
 *   expect：{"track", "object", "tag", "stsd_hex"}（track<0 表示添加失败，object 是实际传给 libmov 的对象）
 */

#include <json/json.h>

#include <cstdint>
#include <cstring>
#include <iostream>
#include <string>
#include <vector>

#include "Extension/Frame.h"
#include "mov-buffer.h"
#include "mov-format.h"
#include "mov-writer.h"

using namespace mediakit;

namespace {

// 把字节串写成小写十六进制。
std::string toHex(const uint8_t *data, size_t bytes) {
    static const char *kHex = "0123456789abcdef";
    std::string out;
    out.reserve(bytes * 2);
    for (size_t i = 0; i < bytes; ++i) {
        out.push_back(kHex[data[i] >> 4]);
        out.push_back(kHex[data[i] & 0x0f]);
    }
    return out;
}

// 把十六进制字符串解成字节串；非法字符按 0 处理，仅用于探针内嵌固定输入。
std::vector<uint8_t> fromHex(const std::string &hex) {
    auto digit = [](char c) -> int {
        if (c >= '0' && c <= '9') return c - '0';
        if (c >= 'a' && c <= 'f') return c - 'a' + 10;
        if (c >= 'A' && c <= 'F') return c - 'A' + 10;
        return 0;
    };
    std::vector<uint8_t> out;
    for (size_t i = 0; i + 1 < hex.size(); i += 2) {
        out.push_back(static_cast<uint8_t>((digit(hex[i]) << 4) | digit(hex[i + 1])));
    }
    return out;
}

// 内存缓冲：支持 libmov 的写、定位和读取回调，按写入位置自动扩展。
struct MemFile {
    std::vector<uint8_t> data;
    size_t pos = 0;
};

// libmov 写回调：从当前位置写入并在必要时扩展缓冲区。
int memWrite(void *param, const void *buf, uint64_t bytes) {
    auto *f = static_cast<MemFile *>(param);
    if (f->pos + bytes > f->data.size()) {
        f->data.resize(static_cast<size_t>(f->pos + bytes));
    }
    if (bytes > 0) {
        std::memcpy(f->data.data() + f->pos, buf, static_cast<size_t>(bytes));
    }
    f->pos += static_cast<size_t>(bytes);
    return 0;
}

// libmov 读回调：超出已写范围时按 0 填充，正常写出不依赖读取。
int memRead(void *param, void *buf, uint64_t bytes) {
    auto *f = static_cast<MemFile *>(param);
    std::memset(buf, 0, static_cast<size_t>(bytes));
    if (f->pos < f->data.size()) {
        size_t n = std::min(static_cast<size_t>(bytes), f->data.size() - f->pos);
        std::memcpy(buf, f->data.data() + f->pos, n);
    }
    f->pos += static_cast<size_t>(bytes);
    return 0;
}

// libmov 定位回调：支持从头和从尾定位。
int memSeek(void *param, int64_t offset) {
    auto *f = static_cast<MemFile *>(param);
    int64_t base = offset >= 0 ? offset : static_cast<int64_t>(f->data.size()) + offset;
    if (base < 0) return -1;
    f->pos = static_cast<size_t>(base);
    return 0;
}

// libmov 当前位置回调。
int64_t memTell(void *param) {
    auto *f = static_cast<MemFile *>(param);
    return static_cast<int64_t>(f->pos);
}

// 递归解析盒子树，找到第一个 stsd 盒子并把载荷（不含 8 字节盒子头）复制出来。
bool findStsd(const uint8_t *buf, size_t len, std::vector<uint8_t> &payload) {
    size_t off = 0;
    while (off + 8 <= len) {
        uint64_t size = (static_cast<uint64_t>(buf[off]) << 24) | (static_cast<uint64_t>(buf[off + 1]) << 16) |
                        (static_cast<uint64_t>(buf[off + 2]) << 8) | buf[off + 3];
        const char *type = reinterpret_cast<const char *>(buf + off + 4);
        size_t header = 8;
        if (size == 1 && off + 16 <= len) {
            size = 0;
            for (int i = 0; i < 8; ++i) size = (size << 8) | buf[off + 8 + i];
            header = 16;
        } else if (size == 0) {
            size = len - off;
        }
        if (size < header || off + size > len) {
            return false;
        }
        if (std::memcmp(type, "stsd", 4) == 0) {
            payload.assign(buf + off + header, buf + off + size);
            return true;
        }
        if (std::memcmp(type, "moov", 4) == 0 || std::memcmp(type, "trak", 4) == 0 ||
            std::memcmp(type, "mdia", 4) == 0 || std::memcmp(type, "minf", 4) == 0 ||
            std::memcmp(type, "stbl", 4) == 0) {
            if (findStsd(buf + off + header, static_cast<size_t>(size - header), payload)) {
                return true;
            }
        }
        off += static_cast<size_t>(size);
    }
    return false;
}

// 一个样本描述用例的输入。
struct DescCase {
    std::string name;
    int codec_id;
    bool video;
    int width;
    int height;
    int channels;
    int sample_bits;
    int sample_rate;
    std::string extra_hex;
};

// 用给定参数调用 libmov 写下单轨 MP4，产出样本描述盒子信息。
Json::Value runDescCase(const DescCase &c) {
    MemFile file;
    mov_buffer_t io = {memRead, memWrite, memSeek, memTell};
    mov_writer_t *mov = mov_writer_create(&io, &file, 0);
    int object = getMovIdByCodec(static_cast<CodecId>(c.codec_id));
    auto extra = fromHex(c.extra_hex);
    int track;
    if (c.video) {
        track = mov_writer_add_video(mov, static_cast<uint8_t>(object), c.width, c.height,
                                     extra.empty() ? nullptr : extra.data(), extra.size());
    } else {
        track = mov_writer_add_audio(mov, static_cast<uint8_t>(object), c.channels, c.sample_bits,
                                     c.sample_rate, extra.empty() ? nullptr : extra.data(), extra.size());
    }
    Json::Value expect;
    expect["track"] = track;
    expect["object"] = object;
    std::vector<uint8_t> stsd;
    if (track >= 0) {
        uint8_t sample[4] = {1, 2, 3, 4};
        expect["write"] = mov_writer_write(mov, track, sample, sizeof(sample), 0, 0,
                                            c.video ? MOV_AV_FLAG_KEYFREAME : 0);
        mov_writer_destroy(mov);
        if (findStsd(file.data.data(), file.data.size(), stsd) && stsd.size() >= 8) {
            // stsd 载荷：4 字节版本标志、4 字节条目数，接着是第一个样本描述盒子的 4 字节大小和 4 字节四字符码。
            expect["tag"] = std::string(reinterpret_cast<const char *>(stsd.data() + 12), 4);
            expect["stsd_hex"] = toHex(stsd.data(), stsd.size());
        } else {
            expect["tag"] = "";
            expect["stsd_hex"] = "";
        }
    } else {
        mov_writer_destroy(mov);
        expect["tag"] = "";
        expect["stsd_hex"] = "";
    }
    return expect;
}

// 生成一个样本描述用例的 JSON 对象。
Json::Value makeDescCase(const DescCase &c) {
    Json::Value item;
    item["name"] = c.name;
    Json::Value input;
    input["codec_id"] = c.codec_id;
    input["kind"] = c.video ? "video" : "audio";
    input["width"] = c.width;
    input["height"] = c.height;
    input["channels"] = c.channels;
    input["sample_bits"] = c.sample_bits;
    input["sample_rate"] = c.sample_rate;
    input["extra_hex"] = c.extra_hex;
    item["input"] = input;
    item["expect"] = runDescCase(c);
    return item;
}

}  // namespace

int main() {
    Json::Value root;
    root["probe"] = "mp4write/sampledesc";
    root["upstream"] = "ZLMediaKit/src/Extension/Frame.cpp getMovIdByCodec, media-server/libmov/source/mov-stsd.c";

    Json::Value map(Json::arrayValue);
    for (int id = -1; id <= 23; ++id) {
        Json::Value c;
        c["name"] = "codec_" + std::to_string(id);
        c["input"]["codec_id"] = id;
        c["expect"]["mov_id"] = getMovIdByCodec(static_cast<CodecId>(id));
        map.append(c);
    }
    root["codec_map"] = map;

    // VP8 真实关键帧头、VP9 真实关键帧头、AV1 真实序列头（去掉时间分隔 OBU）、JPEG/MP2V 空 extra。
    const std::string vp8_real = "001f800000000000";
    const std::string vp9_real = "011f800000000000";
    const std::string av1_real = "810000000a0d200000043cffbcdaf92021a004";
    const std::string h266_extra = "01020304deadbeef";
    const std::string esds_extra = "000001b32000043cffbcdaf9";

    std::vector<DescCase> cases = {
        {"vp8_empty", 7, true, 320, 240, 0, 0, 0, ""},
        {"vp8_real", 7, true, 320, 240, 0, 0, 0, vp8_real},
        {"vp8_profile3", 7, true, 63, 1, 0, 0, 0, "031f800000000000"},
        {"vp9_empty", 8, true, 320, 240, 0, 0, 0, ""},
        {"vp9_real", 8, true, 320, 240, 0, 0, 0, vp9_real},
        {"av1_empty", 9, true, 320, 240, 0, 0, 0, ""},
        {"av1_real", 9, true, 320, 240, 0, 0, 0, av1_real},
        {"h266_empty", 11, true, 640, 360, 0, 0, 0, ""},
        {"h266_extra", 11, true, 640, 360, 0, 0, 0, h266_extra},
        {"jpeg_empty", 10, true, 320, 240, 0, 0, 0, ""},
        {"jpeg_extra", 10, true, 320, 240, 0, 0, 0, esds_extra},
        {"mp2v_empty", 22, true, 320, 240, 0, 0, 0, ""},
        {"mp2v_extra", 22, true, 320, 240, 0, 0, 0, esds_extra},
        {"mp2a_44100_stereo_32", 23, false, 0, 0, 2, 32, 44100, ""},
        {"mp2a_44100_stereo_16", 23, false, 0, 0, 2, 16, 44100, ""},
        {"mp2a_44100_mono_16", 23, false, 0, 0, 1, 16, 44100, ""},
        {"mp2a_24000_stereo_32", 23, false, 0, 0, 2, 32, 24000, ""},
        {"mp2a_22050_stereo_32", 23, false, 0, 0, 2, 32, 22050, ""},
        {"mp2a_90000_mono_16", 23, false, 0, 0, 1, 16, 90000, ""},
        {"mp3_44100_stereo_32", 14, false, 0, 0, 2, 32, 44100, ""},
        {"mp3_22050_stereo_32", 14, false, 0, 0, 2, 32, 22050, ""},
    };
    Json::Value arr(Json::arrayValue);
    for (const auto &c : cases) {
        arr.append(makeDescCase(c));
    }
    root["cases"] = arr;
    std::cout << root.toStyledString();
    return 0;
}
