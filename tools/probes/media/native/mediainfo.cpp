/*
 * ZLM-51 媒体地址解析探针：调用上游 MediaInfo::parse，记录各种 URL 写法的解析结果或「抛异常」。
 * 每条 URL 在虚拟主机开启（默认）和关闭（general.enableVhost=0）两种配置下各跑一遍。
 *
 * 用例格式：
 *   input  {url_hex, enable_vhost}
 *   expect {threw} 或 {schema_hex, host_hex, port, vhost_hex, app_hex, stream_hex, params_hex, full_url_hex}
 */

#include <Util/logger.h>
#include <Util/NoticeCenter.h>
#include <json/json.h>

#include <iostream>
#include <string>
#include <vector>

#include "Common/MediaSource.h"
#include "Common/config.h"

using namespace mediakit;

namespace {

// 丢弃全部日志的通道，避免上游日志混进标准输出的 JSON。
class NullChannel : public toolkit::LogChannel {
public:
    NullChannel() : toolkit::LogChannel("null") {}
    void write(const toolkit::Logger &, const toolkit::LogContextPtr &) override {}
};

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

// 语料：典型写法和怪癖写法。
std::vector<std::string> corpus() {
    return {
        "", "rtmp://", "rtmp:///", "rtmp://host", "rtmp://host/", "rtmp://host//", "rtmp://host/app", "rtmp://host/app/",
        "rtmp://host/app/stream", "rtmp://host/app/stream/", "rtmp://host/app/a/b/c", "rtmp://host/app//stream",
        "rtmp://host/app/a//b", "rtmp://host//app/stream", "rtmp://127.0.0.1/live/test", "rtmp://127.0.0.1:1935/live/test",
        "rtmp://localhost/live/test", "rtmp://localhost:1935/live/test", "rtmp://LOCALHOST/live/test",
        "rtmp://www.example.com/live/test", "rtmp://www.example.com:8080/live/test", "rtmp://WWW.Example.COM/live/test",
        "rtmp://[::1]/live/test", "rtmp://[::1]:1935/live/test", "rtmp://[fe80::1]:554/live/test", "rtmp://[::]/live/test",
        "rtmp://[::1/live/test", "rtmp://::1/live/test", "rtmp://[abc]/live/test", "rtmp://[abc]:80/live/test",
        "rtmp://a]/live/test", "rtmp://host:/live/test", "rtmp://:80/live/test", "rtmp://host:80/live/test",
        "rtmp://host:0/live/test", "rtmp://host:65535/live/test", "rtmp://host:65536/live/test", "rtmp://host:70000/live/test",
        "rtmp://host:-1/live/test", "rtmp://host:+80/live/test", "rtmp://host:080/live/test", "rtmp://host:80abc/live/test",
        "rtmp://host:abc/live/test", "rtmp://host:1:2/live/test", "rtmp://host: 80/live/test", "rtmp://host:99999999999/live/test",
        "rtmp://user:pass@host/live/test", "rtmp://user:pass@host:1935/live/test", "rtmp://user@host/live/test",
        "rtsp://host:554/live/test?vhost=v1", "rtsp://127.0.0.1/live/test?vhost=v1", "rtsp://host/live/test?VHOST=v2",
        "rtsp://host/live/test?vhost=", "rtsp://host/live/test?vhost", "rtsp://127.0.0.1/live/test?vhost=",
        "rtsp://127.0.0.1/live/test?a=1&vhost=v1&b=2", "rtsp://127.0.0.1/live/test?vhost=v1&vhost=v2",
        "rtsp://127.0.0.1/live/test?vhost=%20v", "rtsp://127.0.0.1/live/test?vhost= v ", "rtsp://127.0.0.1/live/test?a=b?c",
        "rtsp://127.0.0.1/live/test?", "rtsp://127.0.0.1/live/test??", "rtsp://127.0.0.1/live?x=1", "rtsp://127.0.0.1?x=1",
        "rtsp://127.0.0.1/live/te st", "rtsp://127.0.0.1/live/%E4%B8%AD", "rtsp://127.0.0.1/\xe7\x9b\xb4\xe6\x92\xad/\xe6\xb5\x8b\xe8\xaf\x95",
        "rtsp://127.0.0.1/live/a%2Fb", "rtsp://127.0.0.1/live/a+b", "rtsp://127.0.0.1/live/a#b", "rtsp://127.0.0.1/live/a;b=c",
        "rtsp://127.0.0.1/live/test.sdp", "rtsp://127.0.0.1/live/test/trackID=0", "rtsp://127.0.0.1/live/.", "rtsp://127.0.0.1/live/..",
        "http://host/live/test.live.flv", "http://host/live/test.live.flv?vhost=v", "http://host:8080/live/test/hls.m3u8",
        "https://host/live/test", "ws://host/live/test.live.flv", "webrtc://host/live/test", "srt://host/live/test",
        "host/live/test", "host:80/live/test", "127.0.0.1/live/test", "/live/test", "live/test", "test", "/", "//", "///", "a/b",
        "://host/live/test", "rtmp:/host/live/test", "rtmp:host/live/test", "rtmp://rtmp://host/live/test",
        "rtmp://host/live/rtmp://x/y", "RTMP://host/live/test", "Rtsp://Host/Live/Test",
        "rtmp://__defaultVhost__/live/test", "rtmp://my.vhost.com/live/test?vhost=__defaultVhost__",
        "rtmp://10.0.0.1/live/test", "rtmp://256.1.1.1/live/test", "rtmp://1.2.3/live/test", "rtmp://1.2.3.4.5/live/test",
        "rtmp://0.0.0.0/live/test", "rtmp://[::ffff:1.2.3.4]/live/test", "rtmp://host/live/test?a=1#frag",
        std::string("rtmp://host/live/te\0st", 22), std::string(300, 'a'), "rtmp://" + std::string(300, 'h') + "/live/test",
        "rtmp://host/" + std::string(300, 'a') + "/" + std::string(300, 'b'),
    };
}

// 对一条 URL 在当前配置下解析，写出一条用例。
void addCase(Json::Value &cases, size_t idx, const std::string &url, bool enableVhost) {
    Json::Value c;
    c["name"] = std::string("mediainfo_") + (enableVhost ? "vhost_" : "novhost_") + std::to_string(idx);
    c["input"]["url_hex"] = toHex(url);
    c["input"]["enable_vhost"] = enableVhost;
    try {
        MediaInfo info(url);
        auto &e = c["expect"];
        e["schema_hex"] = toHex(info.schema);
        e["host_hex"] = toHex(info.host);
        e["port"] = (int) info.port;
        e["vhost_hex"] = toHex(info.vhost);
        e["app_hex"] = toHex(info.app);
        e["stream_hex"] = toHex(info.stream);
        e["params_hex"] = toHex(info.params);
        e["full_url_hex"] = toHex(info.full_url);
    } catch (std::exception &) {
        c["expect"]["threw"] = true;
    }
    cases.append(c);
}

// 设置虚拟主机开关并广播配置重载，让上游缓存的 GET_CONFIG 变量刷新。
void setEnableVhost(bool on) {
    toolkit::mINI::Instance()[General::kEnableVhost] = on ? "1" : "0";
    toolkit::NoticeCenter::Instance().emitEvent(Broadcast::kBroadcastReloadConfig);
}

}  // namespace

int main() {
    toolkit::Logger::Instance().add(std::make_shared<NullChannel>());
    Json::Value root;
    root["probe"] = "media/mediainfo";
    root["upstream"] = "ZLMediaKit/src/Common/MediaSource.cpp (MediaInfo::parse), Parser.cpp (splitUrl)";
    Json::Value cases(Json::arrayValue);
    auto urls = corpus();
    for (bool on : {true, false}) {
        setEnableVhost(on);
        for (size_t i = 0; i < urls.size(); ++i) {
            addCase(cases, i, urls[i], on);
        }
    }
    root["cases"] = cases;
    std::cout << root.toStyledString();
    return 0;
}
