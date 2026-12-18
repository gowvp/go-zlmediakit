/*
 * ZLM-39 RTP 轨道接收探针：用上游 Rtsp/RtpReceiver.cpp 的 RtpTrackImp::inputRtp，
 * 对一批构造的 RTP 报文记录：是否被接受、是否抛异常、输出的包（长度、前 4 字节 TCP 头、时间戳、ntp）、
 * 排序后输出的 seq 序列、锁定的 SSRC。不含依赖真实时间的路径（SSRC 3 秒切换、没有 SR 时的 NTP 时间戳）。
 *
 * 每个用例：input：{"ops":[...]}，op 取值：
 *     {"op":"in","type":0|1,"rate":N,"hex":"..."}   输入一个 RTP 包
 *     {"op":"ntp","rtp":N,"ms":N}                  设置 NTP（都为 0 表示直接用 rtp 时间戳换算）
 *     {"op":"pt","v":N}                            设置期望的 payload type
 *     {"op":"clear"}
 *   expect：{"steps":[每个 op 一条]}：in 为 {"result":"ok|null|throws","what", "size","head","stamp","ntp","rate","type"}，
 *           每一步还带当前 "ssrc"、"jitter" 和这一步新排序输出的 "sorted"。
 */

#include <Util/logger.h>
#include <json/json.h>

#include <cstdint>
#include <iostream>
#include <string>
#include <vector>

#include "Rtsp/RtpReceiver.h"

using namespace mediakit;

namespace {

// 丢弃全部日志的通道，避免上游日志混进标准输出的 JSON。
class NullChannel : public toolkit::LogChannel {
public:
    NullChannel() : toolkit::LogChannel("null") {}
    void write(const toolkit::Logger &, const toolkit::LogContextPtr &) override {}
};

using Bytes = std::vector<uint8_t>;

void u8(Bytes &b, uint32_t v) { b.push_back(v & 0xFF); }
void u16(Bytes &b, uint32_t v) { u8(b, v >> 8); u8(b, v); }
void u32(Bytes &b, uint32_t v) { u16(b, v >> 16); u16(b, v); }

struct RtpSpec {
    uint16_t seq = 0;
    uint32_t ts = 0;
    uint32_t ssrc = 0x11223344;
    uint8_t pt = 96;
    size_t payload = 20;
    int version = 2;
    bool padding = false;
    int padLen = 0;
    int csrc = 0;
    bool ext = false;
    int extWords = 0;
    bool marker = false;
};

// rtp 按规格拼一个 RTP 包。
Bytes rtp(const RtpSpec &s) {
    Bytes b;
    u8(b, (s.version << 6) | (s.padding ? 0x20 : 0) | (s.ext ? 0x10 : 0) | (s.csrc & 0xF));
    u8(b, (s.marker ? 0x80 : 0) | (s.pt & 0x7F));
    u16(b, s.seq);
    u32(b, s.ts);
    u32(b, s.ssrc);
    for (int i = 0; i < s.csrc; ++i) u32(b, 0xC0000000 + i);
    if (s.ext) {
        u16(b, 0xBEDE);
        u16(b, s.extWords);
        for (int i = 0; i < s.extWords; ++i) u32(b, 0xE0000000 + i);
    }
    for (size_t i = 0; i < s.payload; ++i) u8(b, 0x40 + (i & 0x3F));
    if (s.padding) {
        for (int i = 0; i + 1 < s.padLen; ++i) u8(b, 0);
        if (s.padLen > 0) u8(b, s.padLen);
    }
    return b;
}

std::string hexOf(const uint8_t *d, size_t n) {
    static const char *k = "0123456789abcdef";
    std::string s;
    for (size_t i = 0; i < n; ++i) {
        s += k[d[i] >> 4];
        s += k[d[i] & 15];
    }
    return s;
}

struct Op {
    std::string op;
    int type = 0;
    int rate = 90000;
    Bytes data;
    uint32_t rtpStamp = 0;
    uint64_t ms = 0;
    int v = 0;
};

Op in(const Bytes &d, int type = 0, int rate = 90000) {
    Op o;
    o.op = "in";
    o.data = d;
    o.type = type;
    o.rate = rate;
    return o;
}
Op ntp(uint32_t rtpStamp, uint64_t ms) {
    Op o;
    o.op = "ntp";
    o.rtpStamp = rtpStamp;
    o.ms = ms;
    return o;
}
Op pt(int v) {
    Op o;
    o.op = "pt";
    o.v = v;
    return o;
}
Op clearOp() {
    Op o;
    o.op = "clear";
    return o;
}

void runCase(Json::Value &cases, const std::string &name, const std::vector<Op> &ops) {
    RtpTrackImp track;
    std::vector<uint16_t> sorted;
    track.setOnSorted([&](RtpPacket::Ptr p) { sorted.push_back(p->getSeq()); });

    Json::Value steps(Json::arrayValue), inOps(Json::arrayValue);
    for (auto &o : ops) {
        sorted.clear();
        Json::Value step, iv;
        iv["op"] = o.op;
        if (o.op == "in") {
            iv["type"] = o.type;
            iv["rate"] = o.rate;
            iv["hex"] = hexOf(o.data.data(), o.data.size());
            try {
                Bytes copy = o.data;
                auto p = track.inputRtp((TrackType)o.type, o.rate, copy.data(), copy.size());
                if (!p) {
                    step["result"] = "null";
                } else {
                    step["result"] = "ok";
                    step["size"] = (Json::UInt64)p->size();
                    step["head"] = hexOf((const uint8_t *)p->data(), 4);
                    step["stamp"] = p->getStamp();
                    step["ntp"] = (Json::UInt64)p->ntp_stamp;
                    step["rate"] = p->sample_rate;
                    step["type"] = (int)p->type;
                }
            } catch (std::exception &ex) {
                step["result"] = "throws";
                step["what"] = ex.what();
            }
        } else if (o.op == "ntp") {
            iv["rtp"] = o.rtpStamp;
            iv["ms"] = (Json::UInt64)o.ms;
            track.setNtpStamp(o.rtpStamp, o.ms);
        } else if (o.op == "pt") {
            iv["v"] = o.v;
            track.setPayloadType(o.v);
        } else if (o.op == "clear") {
            track.clear();
        }
        Json::Value so(Json::arrayValue);
        for (auto s : sorted) so.append(s);
        step["sorted"] = so;
        step["ssrc"] = track.getSSRC();
        step["jitter"] = (Json::UInt64)track.getJitterSize();
        steps.append(step);
        inOps.append(iv);
    }
    Json::Value c, input, expect;
    c["name"] = name;
    input["ops"] = inOps;
    expect["steps"] = steps;
    c["input"] = input;
    c["expect"] = expect;
    cases.append(c);
}

RtpSpec seq(uint16_t s, uint32_t ts = 0) {
    RtpSpec r;
    r.seq = s;
    r.ts = ts ? ts : s * 3000u;
    return r;
}

void buildCases(Json::Value &cases) {
    // 每个用例开头设置 ntp(0,0)：直接用 rtp 时间戳换算，避免依赖系统时钟。
    runCase(cases, "normal_sequence", {ntp(0, 0), in(rtp(seq(100))), in(rtp(seq(101))), in(rtp(seq(102)))});
    runCase(cases, "reorder", {ntp(0, 0), in(rtp(seq(100))), in(rtp(seq(102))), in(rtp(seq(101))), in(rtp(seq(103)))});
    runCase(cases, "audio_type", {ntp(0, 0), in(rtp(seq(1)), 1, 8000), in(rtp(seq(2)), 1, 8000)});
    runCase(cases, "ntp_from_sr", {ntp(90000, 1700000000000ull), in(rtp(seq(5, 90000))), in(rtp(seq(6, 93600)))});
    runCase(cases, "ntp_from_sr_before_sr_stamp", {ntp(90000, 1700000000000ull), in(rtp(seq(5, 90000))), in(rtp(seq(6, 86400)))});
    runCase(cases, "ntp_disabled_after_set", {ntp(90000, 1700000000000ull), ntp(0, 0), in(rtp(seq(5, 180000)))});
    runCase(cases, "short_11_bytes", {ntp(0, 0), in(Bytes(11, 0x80))});
    runCase(cases, "empty", {ntp(0, 0), in(Bytes())});
    runCase(cases, "exactly_12_bytes", {ntp(0, 0), [] {
                                           RtpSpec s = seq(1);
                                           s.payload = 0;
                                           return in(rtp(s));
                                       }()});
    runCase(cases, "huge_packet", {ntp(0, 0), [] {
                                      RtpSpec s = seq(1);
                                      s.payload = 1024 * 10 + 1;
                                      return in(rtp(s));
                                  }()});
    runCase(cases, "max_size_packet", {ntp(0, 0), [] {
                                          RtpSpec s = seq(1);
                                          s.payload = 1024 * 10 - 12;
                                          return in(rtp(s));
                                      }()});
    runCase(cases, "sample_rate_zero", {ntp(0, 0), in(rtp(seq(1)), 0, 0)});
    runCase(cases, "version_1", {ntp(0, 0), [] {
                                    RtpSpec s = seq(1);
                                    s.version = 1;
                                    return in(rtp(s));
                                }()});
    runCase(cases, "version_0", {ntp(0, 0), [] {
                                    RtpSpec s = seq(1);
                                    s.version = 0;
                                    return in(rtp(s));
                                }()});
    runCase(cases, "version_3", {ntp(0, 0), [] {
                                    RtpSpec s = seq(1);
                                    s.version = 3;
                                    return in(rtp(s));
                                }()});
    runCase(cases, "csrc_valid", {ntp(0, 0), [] {
                                     RtpSpec s = seq(1);
                                     s.csrc = 3;
                                     return in(rtp(s));
                                 }()});
    runCase(cases, "csrc_truncated", {ntp(0, 0), [] {
                                         RtpSpec s = seq(1);
                                         s.csrc = 3;
                                         auto b = rtp(s);
                                         b.resize(12 + 8);
                                         return in(b);
                                     }()});
    runCase(cases, "ext_valid", {ntp(0, 0), [] {
                                    RtpSpec s = seq(1);
                                    s.ext = true;
                                    s.extWords = 2;
                                    return in(rtp(s));
                                }()});
    runCase(cases, "ext_truncated_header", {ntp(0, 0), [] {
                                               RtpSpec s = seq(1);
                                               s.ext = true;
                                               s.extWords = 2;
                                               auto b = rtp(s);
                                               b.resize(12 + 2);
                                               return in(b);
                                           }()});
    runCase(cases, "ext_length_exceeds_packet", {ntp(0, 0), [] {
                                                    RtpSpec s = seq(1);
                                                    s.ext = true;
                                                    s.extWords = 2;
                                                    s.payload = 0;
                                                    auto b = rtp(s);
                                                    b[14] = 0x01;
                                                    b[15] = 0x00;
                                                    return in(b);
                                                }()});
    runCase(cases, "ext_and_csrc", {ntp(0, 0), [] {
                                       RtpSpec s = seq(1);
                                       s.ext = true;
                                       s.extWords = 1;
                                       s.csrc = 2;
                                       return in(rtp(s));
                                   }()});
    runCase(cases, "padding_valid", {ntp(0, 0), [] {
                                        RtpSpec s = seq(1);
                                        s.padding = true;
                                        s.padLen = 4;
                                        return in(rtp(s));
                                    }()});
    runCase(cases, "padding_exceeds_payload", {ntp(0, 0), [] {
                                                  RtpSpec s = seq(1);
                                                  s.payload = 2;
                                                  s.padding = true;
                                                  s.padLen = 0;
                                                  auto b = rtp(s);
                                                  b.push_back(200);
                                                  return in(b);
                                              }()});
    runCase(cases, "padding_exactly_payload", {ntp(0, 0), [] {
                                                  RtpSpec s = seq(1);
                                                  s.payload = 0;
                                                  s.padding = true;
                                                  s.padLen = 3;
                                                  return in(rtp(s));
                                              }()});
    runCase(cases, "padding_zero_length", {ntp(0, 0), [] {
                                              RtpSpec s = seq(1);
                                              s.padding = true;
                                              s.padLen = 0;
                                              auto b = rtp(s);
                                              b.push_back(0);
                                              return in(b);
                                          }()});
    runCase(cases, "pt_lock_first_wins", {ntp(0, 0), in(rtp(seq(1))), [] {
                                             RtpSpec s = seq(2);
                                             s.pt = 97;
                                             return in(rtp(s));
                                         }(),
                                         in(rtp(seq(3)))});
    runCase(cases, "pt_preset_matches", {ntp(0, 0), pt(96), in(rtp(seq(1)))});
    runCase(cases, "pt_preset_mismatch", {ntp(0, 0), pt(8), in(rtp(seq(1))), in(rtp(seq(2)))});
    runCase(cases, "pt_ff_not_locked", {ntp(0, 0), pt(255), in(rtp(seq(1)))});
    runCase(cases, "marker_bit_ignored_for_pt", {ntp(0, 0), [] {
                                                    RtpSpec s = seq(1);
                                                    s.marker = true;
                                                    return in(rtp(s));
                                                }(),
                                                in(rtp(seq(2)))});
    runCase(cases, "ssrc_lock_mismatch_dropped", {ntp(0, 0), in(rtp(seq(1))), [] {
                                                     RtpSpec s = seq(2);
                                                     s.ssrc = 0x99999999;
                                                     return in(rtp(s));
                                                 }(),
                                                 in(rtp(seq(2)))});
    runCase(cases, "ssrc_zero_not_locked", {ntp(0, 0), [] {
                                               RtpSpec s = seq(1);
                                               s.ssrc = 0;
                                               return in(rtp(s));
                                           }(),
                                           [] {
                                               RtpSpec s = seq(2);
                                               s.ssrc = 0x55;
                                               return in(rtp(s));
                                           }(),
                                           in(rtp(seq(3)))});
    runCase(cases, "clear_resets_ssrc_and_order", {ntp(0, 0), in(rtp(seq(10))), in(rtp(seq(11))), clearOp(), [] {
                                                      RtpSpec s = seq(500);
                                                      s.ssrc = 0x77;
                                                      return in(rtp(s));
                                                  }()});
    runCase(cases, "clear_keeps_pt_lock", {ntp(0, 0), in(rtp(seq(10))), clearOp(), [] {
                                              RtpSpec s = seq(11);
                                              s.pt = 111;
                                              return in(rtp(s));
                                          }()});
    runCase(cases, "wrap_and_duplicates", {ntp(0, 0), in(rtp(seq(65534))), in(rtp(seq(65535))), in(rtp(seq(0))), in(rtp(seq(0))), in(rtp(seq(1)))});
    runCase(cases, "gap_loss", [] {
        std::vector<Op> v = {ntp(0, 0), in(rtp(seq(10)))};
        for (int i = 20; i < 300; ++i) v.push_back(in(rtp(seq(i))));
        return v;
    }());
    runCase(cases, "payload_bytes_preserved", {ntp(0, 0), [] {
                                                  RtpSpec s = seq(1);
                                                  s.payload = 5;
                                                  return in(rtp(s));
                                              }()});
    runCase(cases, "video_big_stamp_ntp", {ntp(0, 0), [] {
                                              RtpSpec s = seq(1);
                                              s.ts = 4000000000u;
                                              return in(rtp(s));
                                          }()});
    runCase(cases, "audio_48k_ntp", {ntp(0, 0), [] {
                                        RtpSpec s = seq(1);
                                        s.ts = 480000;
                                        return in(rtp(s), 1, 48000);
                                    }()});
}

}  // namespace

int main() {
    toolkit::Logger::Instance().add(std::make_shared<NullChannel>());
    Json::Value cases(Json::arrayValue);
    buildCases(cases);

    Json::Value root;
    root["probe"] = "rtp/track";
    root["upstream"] = "ZLMediaKit/src/Rtsp/RtpReceiver.cpp, ZLMediaKit/src/Rtsp/Rtsp.cpp";
    root["cases"] = cases;
    std::cout << root.toStyledString();
    return 0;
}
