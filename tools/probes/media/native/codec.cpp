/*
 * ZLM-53 编码名称表探针：调用上游 Frame.cpp 的 getCodecName、getTrackType、getTrackString、getCodecId。
 *
 * id 用例：
 *   input：{"id": <整数>}
 *   expect：{"name": 编码名, "track_type": getTrackType 的整数值, "track_string": 轨道类型名}
 * name 用例：
 *   input：{"name_hex": <名字的字节十六进制>}
 *   expect：{"codec_id": getCodecId 的整数值, "track_type": getTrackType(字符串) 的整数值}
 */

#include <json/json.h>

#include <climits>
#include <iostream>
#include <string>
#include <vector>

#include "Extension/Frame.h"

using namespace mediakit;

namespace {

// 把字节串写成小写十六进制。
std::string toHex(const std::string &s) {
    static const char *kHex = "0123456789abcdef";
    std::string out;
    for (unsigned char c : s) {
        out.push_back(kHex[c >> 4]);
        out.push_back(kHex[c & 0x0f]);
    }
    return out;
}

}  // namespace

int main() {
    Json::Value root;
    root["probe"] = "media/codec";
    root["upstream"] = "ZLMediaKit/src/Extension/Frame.h, ZLMediaKit/src/Extension/Frame.cpp";
    Json::Value cases(Json::arrayValue);

    std::vector<int> ids;
    for (int i = -3; i <= 30; ++i) ids.push_back(i);
    for (int v : {99, 100, 255, 256, 1000, 65535, INT_MAX, INT_MIN, -100}) ids.push_back(v);
    for (int id : ids) {
        auto codec = static_cast<CodecId>(id);
        Json::Value c;
        c["name"] = "id_" + std::to_string(id);
        c["input"]["id"] = id;
        c["expect"]["name"] = getCodecName(codec);
        c["expect"]["track_type"] = static_cast<int>(getTrackType(codec));
        c["expect"]["track_string"] = getTrackString(getTrackType(codec));
        cases.append(c);
    }

    const std::vector<std::string> names = {
        "H264", "h264", "H265", "h265", "mpeg4-generic", "MPEG4-GENERIC", "AAC", "aac", "PCMA", "pcma", "PCMU",
        "opus", "OPUS", "L16", "VP8", "vp9", "AV1", "JPEG", "H266", "MP2T", "mp2t", "MPEG", "MP3", "mp3", "ADPCM",
        "SVACV", "SVACA", "G722", "G723", "G728", "G729", "MPV", "MPA", "mpa", "invalid", "", " ", "H264 ", " H264",
        "video", "audio", "application", "VIDEO", "Audio", "text", "H.264", std::string("H264\0x", 5),
        "\xe4\xb8\xad", "g711a", "PCM",
    };
    for (size_t i = 0; i < names.size(); ++i) {
        Json::Value c;
        c["name"] = "name_" + std::to_string(i);
        c["input"]["name_hex"] = toHex(names[i]);
        c["expect"]["codec_id"] = static_cast<int>(getCodecId(names[i]));
        c["expect"]["track_type"] = static_cast<int>(getTrackType(names[i]));
        cases.append(c);
    }
    root["cases"] = cases;
    std::cout << root.toStyledString();
    return 0;
}
