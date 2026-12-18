/*
 * ZLM-39 RTCP 解析探针：用上游 Rtcp/Rtcp.cpp 的 RtcpHeader::loadFromBytes 解析一批构造出来的报文，
 * 把每个解析出的包摘要成 JSON；Go 版 ParseRTCP 逐项对照（包括合法包、截断、越界、数量字段不符、XR 边界）。
 *
 * 每个用例：input：{"hex"}；expect：{"packets":[{pt, count, version, padding, size, ...类型相关字段}]}
 * 数据缓冲后面补 256 个 0 字节，防止上游对畸形包的越界读取读到不确定的内存。
 */

#include <Util/logger.h>
#include <json/json.h>

#include <cstdint>
#include <cstring>
#include <iostream>
#include <string>
#include <vector>

#include "Rtcp/Rtcp.h"

using namespace mediakit;

namespace {

// 丢弃全部日志的通道，避免上游日志混进标准输出的 JSON。
class NullChannel : public toolkit::LogChannel {
public:
    NullChannel() : toolkit::LogChannel("null") {}
    void write(const toolkit::Logger &, const toolkit::LogContextPtr &) override {}
};

using Bytes = std::vector<uint8_t>;

// 固定种子的线性同余随机数。
struct Rng {
    uint64_t s;
    explicit Rng(uint64_t seed) : s(seed) {}
    uint32_t next() {
        s = s * 6364136223846793005ULL + 1442695040888963407ULL;
        return (uint32_t)(s >> 33);
    }
};

void u8(Bytes &b, uint32_t v) { b.push_back(v & 0xFF); }
void u16(Bytes &b, uint32_t v) { u8(b, v >> 8); u8(b, v); }
void u32(Bytes &b, uint32_t v) { u16(b, v >> 16); u16(b, v); }
void zeros(Bytes &b, size_t n) { b.insert(b.end(), n, 0); }
void cat(Bytes &a, const Bytes &b) { a.insert(a.end(), b.begin(), b.end()); }

// pkt 拼一个 RTCP 包：payload 不足 4 字节倍数时补零；declared 为 -1 时 length 字段按实际长度算，否则用指定值。
Bytes pkt(int pt, int count, const Bytes &payload, int declared = -1, bool padding = false) {
    Bytes p = payload;
    while (p.size() % 4) p.push_back(0);
    Bytes b;
    u8(b, 0x80 | (padding ? 0x20 : 0) | (count & 0x1F));
    u8(b, pt);
    u16(b, declared >= 0 ? declared : (int)(p.size() / 4));
    cat(b, p);
    return b;
}

Bytes reportItem(uint32_t ssrc, uint8_t fraction, uint32_t cumulative) {
    Bytes b;
    u32(b, ssrc);
    u8(b, fraction);
    u8(b, cumulative >> 16);
    u16(b, cumulative);
    u16(b, 2);       // seq_cycles
    u16(b, 0x1234);  // seq_max
    u32(b, 77);      // jitter
    u32(b, 0xAABBCCDD);
    u32(b, 0x11223344);
    return b;
}

Bytes sr(int count, int items, int declared = -1) {
    Bytes p;
    u32(p, 0x01020304);
    u32(p, 0xE0000000);
    u32(p, 0x80000000);
    u32(p, 90000);
    u32(p, 10);
    u32(p, 1000);
    for (int i = 0; i < items; ++i) cat(p, reportItem(100 + i, 5, 300 + i));
    return pkt(200, count, p, declared);
}

Bytes rr(int count, int items, int declared = -1) {
    Bytes p;
    u32(p, 0x05060708);
    for (int i = 0; i < items; ++i) cat(p, reportItem(200 + i, 9, 400 + i));
    return pkt(201, count, p, declared);
}

Bytes chunk(uint32_t ssrc, uint8_t type, const std::string &text, bool endZero = true) {
    Bytes b;
    u32(b, ssrc);
    u8(b, type);
    u8(b, text.size());
    b.insert(b.end(), text.begin(), text.end());
    if (endZero) u8(b, 0);
    while (b.size() % 4) b.push_back(0);
    return b;
}

Bytes bye(const std::vector<uint32_t> &ssrcs, const std::string &reason, int count = -1) {
    Bytes p;
    for (auto s : ssrcs) u32(p, s);
    if (!reason.empty()) {
        u8(p, reason.size());
        p.insert(p.end(), reason.begin(), reason.end());
    }
    return pkt(203, count >= 0 ? count : (int)ssrcs.size(), p);
}

Bytes fb(int pt, int fmt, uint32_t ssrc, uint32_t media, const Bytes &fci) {
    Bytes p;
    u32(p, ssrc);
    u32(p, media);
    cat(p, fci);
    return pkt(pt, fmt, p);
}

// xrHead 拼 XR 的公共头（不含 4 字节 RTCP 头）：ssrc、bt、reserved、block_length。
Bytes xrBody(uint32_t ssrc, int bt, int blockLength) {
    Bytes p;
    u32(p, ssrc);
    u8(p, bt);
    u8(p, 0);
    u16(p, blockLength);
    return p;
}

Bytes xrDlrr(int items, int blockLength = -1) {
    Bytes p = xrBody(0x11223344, 5, blockLength >= 0 ? blockLength : items * 3);
    for (int i = 0; i < items; ++i) {
        u32(p, 0x01020304 + i * 0x10101010);
        u32(p, 0x05060708 + i * 0x10101010);
        u32(p, 0x090a0b0c + i * 0x10101010);
    }
    return pkt(207, 0, p);
}

Bytes xrRrtr() {
    Bytes p = xrBody(0x11223344, 4, 2);
    u32(p, 0xE1E2E3E4);
    u32(p, 0xF1F2F3F4);
    return pkt(207, 0, p);
}

Bytes xrTb(int items, int blockLength = -1) {
    Bytes p = xrBody(0x11223344, 42, blockLength >= 0 ? blockLength : items);
    for (int i = 0; i < items; ++i) {
        u8(p, 0x12 + i);
        u8(p, 0x34);
        u8(p, 0x56);
        u8(p, 0x78 + i);
    }
    return pkt(207, 0, p);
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

Json::Value itemJson(ReportItem *it) {
    Json::Value v;
    v["ssrc"] = it->ssrc;
    v["fraction"] = (Json::UInt)it->fraction;
    v["cumulative"] = (Json::UInt)it->cumulative;
    v["seq_cycles"] = it->seq_cycles;
    v["seq_max"] = it->seq_max;
    v["jitter"] = it->jitter;
    v["last_sr_stamp"] = it->last_sr_stamp;
    v["delay_since_last_sr"] = it->delay_since_last_sr;
    return v;
}

// describe 把一个解析成功的包摘要成 JSON。size 为声明长度（含 RTCP 头）。
Json::Value describe(RtcpHeader *h) {
    Json::Value v;
    v["pt"] = (Json::UInt)h->pt;
    v["count"] = (Json::UInt)h->report_count;
    v["version"] = (Json::UInt)h->version;
    v["padding"] = (Json::UInt)h->padding;
    auto size = h->getSize();
    v["size"] = (Json::UInt64)size;
    switch ((RtcpType)h->pt) {
        case RtcpType::RTCP_SR: {
            auto p = (RtcpSR *)h;
            v["ssrc"] = p->ssrc;
            v["ntpmsw"] = p->ntpmsw;
            v["ntplsw"] = p->ntplsw;
            v["rtpts"] = p->rtpts;
            v["packet_count"] = p->packet_count;
            v["octet_count"] = p->octet_count;
            Json::Value items(Json::arrayValue);
            for (auto it : p->getItemList()) items.append(itemJson(it));
            v["items"] = items;
            break;
        }
        case RtcpType::RTCP_RR: {
            auto p = (RtcpRR *)h;
            v["ssrc"] = p->ssrc;
            Json::Value items(Json::arrayValue);
            for (auto it : p->getItemList()) items.append(itemJson(it));
            v["items"] = items;
            break;
        }
        case RtcpType::RTCP_SDES: {
            auto p = (RtcpSdes *)h;
            Json::Value chunks(Json::arrayValue);
            size_t offset = 4;
            for (auto c : p->getChunkList()) {
                Json::Value cv;
                cv["ssrc"] = c->ssrc;
                cv["type"] = (Json::UInt)c->type;
                cv["txt_len"] = (Json::UInt)c->txt_len;
                if (offset + SdesChunk::minSize() + c->txt_len <= size) {
                    cv["text"] = std::string(c->text, c->txt_len);
                }
                offset += c->totalBytes();
                chunks.append(cv);
            }
            v["chunks"] = chunks;
            break;
        }
        case RtcpType::RTCP_RTPFB:
        case RtcpType::RTCP_PSFB: {
            auto p = (RtcpFB *)h;
            v["ssrc"] = p->ssrc;
            v["ssrc_media"] = p->ssrc_media;
            try {
                auto n = p->getFciSize();
                v["fci"] = hexOf((const uint8_t *)p->getFciPtr(), n);
            } catch (...) {
                v["fci_throws"] = true;
            }
            break;
        }
        case RtcpType::RTCP_BYE: {
            auto p = (RtcpBye *)h;
            Json::Value ssrcs(Json::arrayValue);
            for (auto s : p->getSSRC()) ssrcs.append(*s);
            v["ssrcs"] = ssrcs;
            v["reason"] = p->getReason();
            break;
        }
        case RtcpType::RTCP_XR: {
            auto x = (RtcpXRRRTR *)h;
            v["bt"] = (Json::UInt)x->bt;
            v["xr_ssrc"] = x->ssrc;
            v["block_length"] = (Json::UInt)x->block_length;
            if (x->bt == 4) {
                v["ntpmsw"] = x->ntpmsw;
                v["ntplsw"] = x->ntplsw;
            } else if (x->bt == 5) {
                Json::Value items(Json::arrayValue);
                for (size_t i = 0; i < x->block_length / 3; ++i) {
                    Json::Value iv;
                    auto d = (RtcpXRDLRR *)h;
                    auto list = d->getItemList();
                    if (i >= list.size()) break;
                    iv["ssrc"] = list[i]->ssrc;
                    iv["lrr"] = list[i]->lrr;
                    iv["dlrr"] = list[i]->dlrr;
                    items.append(iv);
                }
                v["items"] = items;
            } else if (x->bt == 42) {
                Json::Value items(Json::arrayValue);
                for (auto it : ((RtcpXRTargetBitrate *)h)->getItemList()) {
                    Json::Value iv;
                    iv["spatial_layer"] = (Json::UInt)it->spatial_layer;
                    iv["temporal_layer"] = (Json::UInt)it->temporal_layer;
                    iv["target_bitrate"] = (Json::UInt)it->target_bitrate;
                    items.append(iv);
                }
                v["items"] = items;
            }
            break;
        }
        default:
            break;
    }
    return v;
}

void addCase(Json::Value &cases, const std::string &name, const Bytes &input) {
    Bytes buf = input;
    zeros(buf, 256);
    auto packets = RtcpHeader::loadFromBytes((char *)buf.data(), input.size());
    Json::Value list(Json::arrayValue);
    for (auto p : packets) list.append(describe(p));

    Json::Value c, in, expect;
    c["name"] = name;
    in["hex"] = hexOf(input.data(), input.size());
    expect["packets"] = list;
    c["input"] = in;
    c["expect"] = expect;
    cases.append(c);
}

Bytes truncate(const Bytes &b, size_t n) { return Bytes(b.begin(), b.begin() + std::min(n, b.size())); }

void buildCases(Json::Value &cases) {
    // SR / RR
    addCase(cases, "sr_0_items", sr(0, 0));
    addCase(cases, "sr_1_item", sr(1, 1));
    addCase(cases, "sr_2_items", sr(2, 2));
    addCase(cases, "sr_count_too_big", sr(3, 1));
    addCase(cases, "sr_count_31_no_items", sr(31, 0));
    addCase(cases, "sr_count_0_with_item", sr(0, 1));
    addCase(cases, "sr_too_short", pkt(200, 0, Bytes(20, 1)));
    addCase(cases, "sr_header_plus_ssrc_only", pkt(200, 0, Bytes(4, 1)));
    addCase(cases, "sr_declared_longer_than_data", sr(1, 1, 40));
    addCase(cases, "sr_declared_shorter_than_data", sr(1, 1, 6));
    addCase(cases, "rr_0_items", rr(0, 0));
    addCase(cases, "rr_1_item", rr(1, 1));
    addCase(cases, "rr_3_items", rr(3, 3));
    addCase(cases, "rr_count_too_big", rr(4, 2));
    addCase(cases, "rr_ssrc_only_count_1", rr(1, 0));
    addCase(cases, "rr_too_short", pkt(201, 0, Bytes()));
    addCase(cases, "rr_partial_item", pkt(201, 1, Bytes(4 + 12, 7)));

    // SDES
    {
        Bytes p;
        cat(p, chunk(0x0A0B0C0D, 1, "cname"));
        addCase(cases, "sdes_1_chunk", pkt(202, 1, p));
        cat(p, chunk(0x01010101, 2, "ab"));
        addCase(cases, "sdes_2_chunks", pkt(202, 2, p));
        addCase(cases, "sdes_count_too_big", pkt(202, 5, p));
        addCase(cases, "sdes_count_0", pkt(202, 0, p));
        Bytes q;
        u32(q, 0x01020304);
        u8(q, 1);
        u8(q, 200);
        zeros(q, 6);
        addCase(cases, "sdes_txt_len_overrun", pkt(202, 1, q));
        addCase(cases, "sdes_header_only_data_zero", pkt(202, 1, Bytes(4, 0)));
        addCase(cases, "sdes_empty_payload_followed_by_sr", [&] {
            Bytes b = pkt(202, 0, Bytes());
            cat(b, sr(0, 0));
            return b;
        }());
    }

    // BYE
    addCase(cases, "bye_1_ssrc", bye({0x01020304}, ""));
    addCase(cases, "bye_1_ssrc_reason", bye({0x01020304}, "bye now"));
    addCase(cases, "bye_2_ssrc_reason", bye({1, 2}, "x"));
    addCase(cases, "bye_count_0", bye({}, ""));
    addCase(cases, "bye_count_0_reason", bye({}, "gone"));
    addCase(cases, "bye_count_too_big", bye({7}, "", 3));
    addCase(cases, "bye_count_too_big_reason", bye({7}, "abc", 4));
    addCase(cases, "bye_reason_len_overrun", [] {
        Bytes p;
        u32(p, 9);
        u8(p, 100);
        p.push_back('a');
        p.push_back('b');
        p.push_back('c');
        return pkt(203, 1, p);
    }());
    addCase(cases, "bye_length0_then_sr", [] {
        Bytes b = pkt(203, 0, Bytes());
        cat(b, sr(0, 0));
        return b;
    }());

    // 反馈包
    addCase(cases, "rtpfb_nack", fb(205, 1, 1, 2, Bytes{0x00, 0x64, 0x00, 0x03}));
    addCase(cases, "psfb_pli", fb(206, 1, 1, 2, Bytes()));
    addCase(cases, "psfb_fir", fb(206, 4, 1, 0, Bytes{0, 0, 0, 5, 1, 0, 0, 0}));
    addCase(cases, "psfb_remb", fb(206, 15, 1, 0, Bytes{'R', 'E', 'M', 'B', 1, 0x12, 0x34, 0x56, 0, 0, 0, 5}));
    addCase(cases, "fb_too_short", pkt(205, 1, Bytes(4, 1)));
    addCase(cases, "fb_with_padding", [] {
        Bytes p;
        u32(p, 1);
        u32(p, 2);
        u32(p, 0x11111111);
        p[p.size() - 1] = 4;
        return pkt(205, 1, p, -1, true);
    }());
    addCase(cases, "fb_padding_too_big", [] {
        Bytes p;
        u32(p, 1);
        u32(p, 2);
        p.push_back(0);
        p.push_back(0);
        p.push_back(0);
        p.push_back(200);
        return pkt(206, 1, p, -1, true);
    }());

    // XR
    addCase(cases, "xr_rrtr", xrRrtr());
    addCase(cases, "xr_rrtr_wrong_size", [] {
        Bytes p = xrBody(1, 4, 2);
        zeros(p, 12);
        return pkt(207, 0, p);
    }());
    addCase(cases, "xr_dlrr_1", xrDlrr(1));
    addCase(cases, "xr_dlrr_2", xrDlrr(2));
    addCase(cases, "xr_dlrr_0", xrDlrr(0));
    addCase(cases, "xr_dlrr_block_not_multiple_of_3", xrDlrr(2, 4));
    addCase(cases, "xr_dlrr_block_too_big", xrDlrr(1, 6));
    addCase(cases, "xr_dlrr_block_ffff", xrDlrr(1, 0xFFFF));
    addCase(cases, "xr_dlrr_block_less_than_items", xrDlrr(2, 3));
    addCase(cases, "xr_tb_1", xrTb(1));
    addCase(cases, "xr_tb_2", xrTb(2));
    addCase(cases, "xr_tb_block_too_big", xrTb(1, 2));
    addCase(cases, "xr_tb_block_ffff", xrTb(1, 0xFFFF));
    addCase(cases, "xr_tb_block_less_than_items", xrTb(3, 1));
    addCase(cases, "xr_unknown_bt", pkt(207, 0, xrBody(1, 99, 0)));
    addCase(cases, "xr_bt_0_valid_len", pkt(207, 0, xrBody(1, 0, 0)));
    addCase(cases, "xr_len_8_physical_12", Bytes([] {
        Bytes b = pkt(207, 0, xrBody(0x11223344, 5, 3));
        b[3] = 1;
        return b;
    }()));
    addCase(cases, "xr_8_bytes", pkt(207, 0, Bytes(4, 0x11)));
    addCase(cases, "xr_declared_12_block_3", [] {
        Bytes b = pkt(207, 0, xrBody(0x11223344, 5, 3));
        return truncate(b, 12);
    }());
    addCase(cases, "xr_then_sr_compound", [] {
        Bytes b = xrDlrr(1);
        cat(b, sr(0, 0));
        return b;
    }());

    // 复合包与异常报文
    addCase(cases, "compound_sr_sdes", [] {
        Bytes b = sr(1, 1);
        cat(b, pkt(202, 1, chunk(1, 1, "host")));
        return b;
    }());
    addCase(cases, "compound_rr_bye", [] {
        Bytes b = rr(1, 1);
        cat(b, bye({5}, "done"));
        return b;
    }());
    addCase(cases, "compound_sr_then_garbage_pt", [] {
        Bytes b = sr(0, 0);
        cat(b, pkt(210, 0, Bytes(4, 0)));
        cat(b, rr(0, 0));
        return b;
    }());
    addCase(cases, "compound_app_skipped", [] {
        Bytes b = pkt(204, 0, Bytes(8, 1));
        cat(b, rr(0, 0));
        return b;
    }());
    addCase(cases, "pt_0", pkt(0, 0, Bytes(8, 0)));
    addCase(cases, "pt_255", pkt(255, 0, Bytes(8, 0)));
    addCase(cases, "version_1_sr", [] {
        Bytes b = sr(0, 0);
        b[0] = (b[0] & 0x3F) | 0x40;
        return b;
    }());
    addCase(cases, "sr_with_padding_bit", [] {
        Bytes b = sr(0, 0);
        b[0] |= 0x20;
        return b;
    }());
    addCase(cases, "only_4_bytes", pkt(201, 0, Bytes()));
    addCase(cases, "only_3_bytes", Bytes{0x80, 201, 0});
    addCase(cases, "empty", Bytes());
    addCase(cases, "five_bytes_len0", Bytes{0x80, 201, 0, 0, 9});
    addCase(cases, "length_ffff", Bytes{0x80, 200, 0xFF, 0xFF, 1, 2, 3, 4, 5});

    // 复合包逐字节截断
    {
        Bytes full = sr(1, 1);
        cat(full, pkt(202, 1, chunk(1, 1, "host")));
        cat(full, bye({5}, "done"));
        for (size_t n = 0; n <= full.size(); n += 3) {
            addCase(cases, "truncate_compound_" + std::to_string(n), truncate(full, n));
        }
    }

    // 随机报文：头部形如合法 RTCP，长度字段、数量字段、类型随机。
    for (int seed = 1; seed <= 40; ++seed) {
        Rng r(seed * 7919);
        Bytes b;
        int packets = 1 + r.next() % 3;
        for (int i = 0; i < packets; ++i) {
            static const int pts[] = {200, 201, 202, 203, 204, 205, 206, 207, 207, 207, 199, 210};
            int pt = pts[r.next() % (sizeof(pts) / sizeof(pts[0]))];
            int words = r.next() % 12;
            Bytes payload;
            for (int k = 0; k < words * 4; ++k) payload.push_back(r.next() & 0xFF);
            if (pt == 207 && payload.size() >= 8 && r.next() % 3) {
                payload[4] = (r.next() % 2) ? 5 : ((r.next() % 2) ? 42 : 4);
                payload[5] = 0;
                payload[6] = 0;
                payload[7] = r.next() % 8;
            }
            int declared = (r.next() % 4 == 0) ? (int)(r.next() % 16) : words;
            b.push_back(0x80 | (r.next() % 2 ? 0x20 : 0) | (r.next() % 6));
            b.push_back(pt);
            u16(b, declared);
            cat(b, payload);
        }
        addCase(cases, "random_" + std::to_string(seed), b);
    }
}

}  // namespace

int main() {
    toolkit::Logger::Instance().add(std::make_shared<NullChannel>());
    Json::Value cases(Json::arrayValue);
    buildCases(cases);

    Json::Value root;
    root["probe"] = "rtp/rtcp";
    root["upstream"] = "ZLMediaKit/src/Rtcp/Rtcp.h, ZLMediaKit/src/Rtcp/Rtcp.cpp";
    root["cases"] = cases;
    std::cout << root.toStyledString();
    return 0;
}
