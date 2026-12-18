/*
 * ZLM-52 时间戳探针：用上游 Common/Stamp.cpp 的 DeltaStamp、Stamp、DtsGenerator、NtpStamp，
 * 对一批固定序列逐步记录输出，Go 版逐值对照。
 * 不含依赖系统时钟的路径：modifyStamp=true（用系统时间生成），以及 NtpStamp 没收到 SR 时的取值。
 *
 * op=stamp   input：{"ops":[...]}，op 取值：
 *              {"op":"revise","who":0|1,"dts","pts"}  输出 {"dts","pts","rel0","rel1"}
 *              {"op":"cfg","who","playback","rollback","max_delta"}（缺省的键不改）
 *              {"op":"sync","who":1,"count"}          让 stamp[who] 同步到另一路
 *              {"op":"reset","who"} {"op":"set_rel","who","value"}
 *            expect：{"outs":[每个 revise 一条]}
 * op=delta   input：{"ops":[{"stamp","rollback","max_delta"(可选)}...]}
 *            expect：{"deltas":[...],"relatives":[...]}（relative 用 relativeStamp 同时累计）
 * op=dts     input：{"pts":[...]}   expect：{"rets":[...],"dts":[...]}
 * op=ntp     input：{"ops":[{"op":"set","rtp","ntp_ms"},{"op":"get","rtp","rate"}]}
 *            expect：{"gets":[...]}
 */

#include <Util/logger.h>
#include <json/json.h>

#include <cstdint>
#include <iostream>
#include <string>
#include <vector>

#include "Common/Stamp.h"

using namespace mediakit;

namespace {

// 丢弃全部日志的通道，避免上游日志混进标准输出的 JSON。
class NullChannel : public toolkit::LogChannel {
public:
    NullChannel() : toolkit::LogChannel("null") {}
    void write(const toolkit::Logger &, const toolkit::LogContextPtr &) override {}
};

struct StampOp {
    std::string op;
    int who = 0;
    int64_t dts = 0, pts = 0;
    int playback = -1, rollback = -1;
    int64_t max_delta = -1;
    int count = 1;
    int64_t value = 0;
};

struct DeltaOp {
    int64_t stamp;
    bool rollback;
    int64_t max_delta;
};

// 固定种子的线性同余随机数，保证每次生成同一批序列。
struct Rng {
    uint64_t s;
    explicit Rng(uint64_t seed) : s(seed) {}
    uint32_t next() {
        s = s * 6364136223846793005ULL + 1442695040888963407ULL;
        return (uint32_t)(s >> 33);
    }
    int64_t range(int64_t lo, int64_t hi) { return lo + (int64_t)(next() % (uint64_t)(hi - lo + 1)); }
};

Json::Value opToJson(const StampOp &o) {
    Json::Value j;
    j["op"] = o.op;
    j["who"] = o.who;
    if (o.op == "revise") {
        j["dts"] = (Json::Int64)o.dts;
        j["pts"] = (Json::Int64)o.pts;
    } else if (o.op == "cfg") {
        j["playback"] = o.playback;
        j["rollback"] = o.rollback;
        j["max_delta"] = (Json::Int64)o.max_delta;
    } else if (o.op == "sync") {
        j["count"] = o.count;
    } else if (o.op == "set_rel") {
        j["value"] = (Json::Int64)o.value;
    }
    return j;
}

StampOp revise(int who, int64_t dts, int64_t pts) {
    StampOp o;
    o.op = "revise";
    o.who = who;
    o.dts = dts;
    o.pts = pts;
    return o;
}

StampOp cfg(int who, int playback, int rollback, int64_t max_delta) {
    StampOp o;
    o.op = "cfg";
    o.who = who;
    o.playback = playback;
    o.rollback = rollback;
    o.max_delta = max_delta;
    return o;
}

StampOp simple(const char *op, int who, int count = 1, int64_t value = 0) {
    StampOp o;
    o.op = op;
    o.who = who;
    o.count = count;
    o.value = value;
    return o;
}

void addStampCase(Json::Value &cases, const std::string &name, const std::vector<StampOp> &ops) {
    Stamp st[2];
    Json::Value in(Json::arrayValue), outs(Json::arrayValue);
    for (auto &o : ops) {
        in.append(opToJson(o));
        Stamp &s = st[o.who];
        if (o.op == "revise") {
            int64_t d = 0, p = 0;
            s.revise(o.dts, o.pts, d, p, false);
            Json::Value r;
            r["dts"] = (Json::Int64)d;
            r["pts"] = (Json::Int64)p;
            r["rel0"] = (Json::Int64)st[0].getRelativeStamp();
            r["rel1"] = (Json::Int64)st[1].getRelativeStamp();
            outs.append(r);
        } else if (o.op == "cfg") {
            if (o.playback >= 0) s.setPlayBack(o.playback != 0);
            if (o.rollback >= 0) s.enableRollback(o.rollback != 0);
            if (o.max_delta >= 0) s.setMaxDelta((size_t)o.max_delta);
        } else if (o.op == "sync") {
            s.syncTo(st[1 - o.who], o.count);
        } else if (o.op == "reset") {
            s.reset();
        } else if (o.op == "set_rel") {
            s.setRelativeStamp(o.value);
        }
    }
    Json::Value c;
    c["name"] = name;
    c["op"] = "stamp";
    c["input"]["ops"] = in;
    c["expect"]["outs"] = outs;
    cases.append(c);
}

void addDeltaCase(Json::Value &cases, const std::string &name, const std::vector<DeltaOp> &ops) {
    DeltaStamp d, d2;
    Json::Value in(Json::arrayValue), deltas(Json::arrayValue), rels(Json::arrayValue);
    for (auto &o : ops) {
        Json::Value j;
        j["stamp"] = (Json::Int64)o.stamp;
        j["rollback"] = o.rollback;
        j["max_delta"] = (Json::Int64)o.max_delta;
        in.append(j);
        if (o.max_delta >= 0) {
            d.setMaxDelta((size_t)o.max_delta);
            d2.setMaxDelta((size_t)o.max_delta);
        }
        // 同一个输入分别喂给两个对象：d 取增量，d2 取累计的相对时间戳，避免互相影响。
        deltas.append((Json::Int64)d.deltaStamp(o.stamp, o.rollback));
        rels.append((Json::Int64)d2.relativeStamp(o.stamp, o.rollback));
    }
    Json::Value c;
    c["name"] = name;
    c["op"] = "delta";
    c["input"]["ops"] = in;
    c["expect"]["deltas"] = deltas;
    c["expect"]["relatives"] = rels;
    cases.append(c);
}

void addDtsCase(Json::Value &cases, const std::string &name, const std::vector<uint64_t> &pts) {
    DtsGenerator g;
    Json::Value in(Json::arrayValue), rets(Json::arrayValue), dts(Json::arrayValue);
    for (auto p : pts) {
        in.append((Json::UInt64)p);
        uint64_t d = 0;
        bool ok = g.getDts(p, d);
        rets.append(ok);
        dts.append((Json::UInt64)d);
    }
    Json::Value c;
    c["name"] = name;
    c["op"] = "dts";
    c["input"]["pts"] = in;
    c["expect"]["rets"] = rets;
    c["expect"]["dts"] = dts;
    cases.append(c);
}

struct NtpOp {
    bool set;
    uint32_t rtp;
    uint64_t ntp_ms;
    uint32_t rate;
};

void addNtpCase(Json::Value &cases, const std::string &name, const std::vector<NtpOp> &ops) {
    NtpStamp n;
    Json::Value in(Json::arrayValue), gets(Json::arrayValue);
    for (auto &o : ops) {
        Json::Value j;
        j["op"] = o.set ? "set" : "get";
        j["rtp"] = (Json::UInt64)o.rtp;
        j["ntp_ms"] = (Json::UInt64)o.ntp_ms;
        j["rate"] = (Json::UInt64)o.rate;
        in.append(j);
        if (o.set) {
            n.setNtpStamp(o.rtp, o.ntp_ms);
        } else {
            gets.append((Json::UInt64)n.getNtpStamp(o.rtp, o.rate));
        }
    }
    Json::Value c;
    c["name"] = name;
    c["op"] = "ntp";
    c["input"]["ops"] = in;
    c["expect"]["gets"] = gets;
    cases.append(c);
}

// 单路视频常规序列：n 帧，间隔 step，B 帧模式时 pts 比 dts 多 cts。
std::vector<StampOp> videoSeq(int who, int n, int64_t start, int64_t step, int64_t cts) {
    std::vector<StampOp> v;
    for (int i = 0; i < n; ++i) v.push_back(revise(who, start + i * step, start + i * step + ((i % 3) ? cts : 0)));
    return v;
}

void stampCases(Json::Value &cases) {
    addStampCase(cases, "normal", videoSeq(0, 20, 1000, 40, 0));
    addStampCase(cases, "start_zero", videoSeq(0, 12, 0, 40, 0));
    addStampCase(cases, "b_frames_cts", videoSeq(0, 20, 5000, 40, 80));
    addStampCase(cases, "big_cts_reset", videoSeq(0, 12, 5000, 40, 900));
    addStampCase(cases, "pts_zero_means_dts", {revise(0, 100, 0), revise(0, 140, 0), revise(0, 180, 0)});
    addStampCase(cases, "same_dts_repeat", {revise(0, 100, 100), revise(0, 100, 120), revise(0, 140, 140), revise(0, 140, 140)});

    std::vector<StampOp> v = videoSeq(0, 6, 10000, 40, 0);
    v.push_back(revise(0, 500, 500));
    for (int i = 1; i < 5; ++i) v.push_back(revise(0, 500 + i * 40, 500 + i * 40));
    addStampCase(cases, "backward_jump", v);

    v = videoSeq(0, 6, 1000, 40, 0);
    v.push_back(revise(0, 1250, 1250));
    v.push_back(revise(0, 1290, 1290));
    v.push_back(revise(0, 90000, 90000));
    v.push_back(revise(0, 90040, 90040));
    addStampCase(cases, "forward_jump", v);

    v = videoSeq(0, 6, 1000, 40, 0);
    v.push_back(revise(0, 1230, 1230));
    v.push_back(revise(0, 1200, 1200));
    v.push_back(revise(0, 1260, 1260));
    addStampCase(cases, "small_backward", v);

    v = {cfg(0, -1, 1, -1)};
    for (auto &o : videoSeq(0, 6, 1000, 40, 0)) v.push_back(o);
    v.push_back(revise(0, 1230, 1230));
    v.push_back(revise(0, 1200, 1200));
    v.push_back(revise(0, 1260, 1260));
    v.push_back(revise(0, 400, 400));
    addStampCase(cases, "rollback_enabled", v);

    v = {cfg(0, 1, -1, -1)};
    for (auto &o : videoSeq(0, 5, 1000, 40, 80)) v.push_back(o);
    v.push_back(revise(0, 500, 500));
    v.push_back(revise(0, 200, 300));
    addStampCase(cases, "playback_mode", v);

    v = {cfg(0, -1, -1, 1000)};
    for (auto &o : videoSeq(0, 4, 1000, 40, 0)) v.push_back(o);
    v.push_back(revise(0, 1800, 1800));
    v.push_back(revise(0, 2900, 2900));
    addStampCase(cases, "max_delta_1000", v);

    v = {cfg(0, -1, -1, 0)};
    for (auto &o : videoSeq(0, 5, 1000, 40, 0)) v.push_back(o);
    addStampCase(cases, "max_delta_0", v);

    v = videoSeq(0, 5, 1000, 40, 0);
    v.push_back(simple("reset", 0));
    for (auto &o : videoSeq(0, 5, 7000, 40, 0)) v.push_back(o);
    addStampCase(cases, "reset_then_reuse", v);

    v = videoSeq(0, 5, 1000, 40, 0);
    v.push_back(simple("set_rel", 0, 1, 5000));
    for (auto &o : videoSeq(0, 3, 1200, 40, 0)) v.push_back(o);
    addStampCase(cases, "set_relative_stamp", v);

    v = {revise(0, -100, -100), revise(0, -60, -60), revise(0, -20, 0), revise(0, 20, 20)};
    addStampCase(cases, "negative_input", v);
    v = {revise(0, 4294967290LL, 4294967290LL), revise(0, 4294967295LL, 4294967295LL), revise(0, 0, 0), revise(0, 40, 40), revise(0, 80, 80)};
    addStampCase(cases, "uint32_wrap", v);
    v = {revise(0, 9000000000000LL, 9000000000000LL), revise(0, 9000000000040LL, 9000000000040LL), revise(0, 9000000000080LL, 9000000000080LL)};
    addStampCase(cases, "huge_values", v);

    // 音视频交错：音频同步到视频（stamp[1] 同步到 stamp[0]）。
    v = {simple("sync", 1, 1)};
    for (int i = 0; i < 20; ++i) {
        v.push_back(revise(0, 1000 + i * 40, 1000 + i * 40));
        v.push_back(revise(1, 1000 + i * 23, 1000 + i * 23));
    }
    addStampCase(cases, "av_interleaved_sync", v);

    v = {simple("sync", 1, 1)};
    for (int i = 0; i < 12; ++i) {
        v.push_back(revise(0, 1000 + i * 40, 1000 + i * 40));
        v.push_back(revise(1, 6000 + i * 23, 6000 + i * 23));
    }
    addStampCase(cases, "av_different_origin", v);

    v = {simple("sync", 1, 5)};
    for (int i = 0; i < 12; ++i) {
        v.push_back(revise(0, 1000 + i * 40, 1000 + i * 40));
        v.push_back(revise(1, 3000 + i * 23, 3000 + i * 23));
    }
    addStampCase(cases, "av_need_sync_count5", v);

    v = {simple("sync", 1, 1), cfg(1, -1, 1, -1)};
    for (int i = 0; i < 12; ++i) {
        v.push_back(revise(0, 1000 + i * 40, 1000 + i * 40));
        v.push_back(revise(1, 1000 + i * 23 - (i == 6 ? 400 : 0), 1000 + i * 23));
    }
    addStampCase(cases, "av_rollback_enabled", v);

    v = {simple("sync", 1, 1)};
    for (int i = 0; i < 12; ++i) {
        v.push_back(revise(0, 1000 + i * 40 + (i == 5 ? 5000 : 0), 1000 + i * 40));
        v.push_back(revise(1, 1000 + i * 23, 1000 + i * 23));
    }
    addStampCase(cases, "av_video_jump", v);

    v = {simple("sync", 1, 1), cfg(1, 1, -1, -1)};
    for (int i = 0; i < 8; ++i) {
        v.push_back(revise(0, 1000 + i * 40, 1000 + i * 40));
        v.push_back(revise(1, 1000 + i * 23, 1000 + i * 23));
    }
    addStampCase(cases, "av_audio_playback", v);

    // 随机序列：正常增长里混入少量回退、跳变、重复。
    for (int seed = 1; seed <= 12; ++seed) {
        Rng r(seed * 7919);
        std::vector<StampOp> s;
        if (seed % 3 == 0) s.push_back(simple("sync", 1, 1 + seed % 4));
        int64_t t0 = 1000 + r.range(0, 5000), t1 = 1000 + r.range(0, 5000);
        for (int i = 0; i < 60; ++i) {
            int who = (seed % 3 == 0) ? (int)(r.next() % 2) : 0;
            int64_t &t = who ? t1 : t0;
            int k = (int)(r.next() % 20);
            if (k == 0) t -= r.range(1, 800);
            else if (k == 1) t += r.range(300, 6000);
            else if (k == 2) {
            } else t += r.range(10, 60);
            int64_t pts = t + ((r.next() % 4 == 0) ? r.range(0, 700) : 0);
            if (seed % 4 == 0 && i == 30) s.push_back(cfg(who, -1, 1, -1));
            s.push_back(revise(who, t, pts));
        }
        addStampCase(cases, "random_" + std::to_string(seed), s);
    }
}

void deltaCases(Json::Value &cases) {
    std::vector<DeltaOp> v;
    for (int i = 0; i < 6; ++i) v.push_back({1000 + i * 40, false, -1});
    addDeltaCase(cases, "delta_normal", v);

    v = {{0, false, -1}, {0, false, -1}, {100, true, -1}, {140, true, -1}};
    addDeltaCase(cases, "delta_zero_first", v);

    v = {{1000, true, -1}, {1040, true, -1}, {900, true, -1}, {600, true, -1}, {700, true, -1}, {2000, true, -1}};
    addDeltaCase(cases, "delta_rollback_allowed", v);

    v = {{1000, false, -1}, {1040, false, -1}, {900, false, -1}, {600, false, -1}, {700, false, -1}, {2000, false, -1}};
    addDeltaCase(cases, "delta_rollback_forbidden", v);

    v = {{1000, true, 10}, {1005, true, -1}, {1020, true, -1}, {1000, true, -1}, {990, true, -1}};
    addDeltaCase(cases, "delta_max_delta_10", v);

    v = {{1000, true, 3000}, {2500, true, -1}, {5400, true, -1}, {900, true, -1}};
    addDeltaCase(cases, "delta_max_delta_3000", v);

    v = {{1000, true, -1}, {1000, true, -1}, {1000, true, -1}, {1040, true, -1}};
    addDeltaCase(cases, "delta_repeat", v);

    v = {{-10, true, -1}, {-5, true, -1}, {0, true, -1}, {5, true, -1}};
    addDeltaCase(cases, "delta_negative", v);
}

void dtsCases(Json::Value &cases) {
    std::vector<uint64_t> v;
    for (int i = 0; i < 12; ++i) v.push_back(1000 + i * 40);
    addDtsCase(cases, "dts_no_b", v);

    // IBBP 结构：pts 序列为 I0 P3 B1 B2 P6 B4 B5 ...
    v.clear();
    int base = 1000;
    v.push_back(base);
    for (int g = 0; g < 8; ++g) {
        v.push_back(base + (g * 3 + 3) * 40);
        v.push_back(base + (g * 3 + 1) * 40);
        v.push_back(base + (g * 3 + 2) * 40);
    }
    addDtsCase(cases, "dts_ibbp", v);

    // IBP 结构：I0 P2 B1 P4 B3 ...
    v.clear();
    v.push_back(base);
    for (int g = 0; g < 12; ++g) {
        v.push_back(base + (g * 2 + 2) * 40);
        v.push_back(base + (g * 2 + 1) * 40);
    }
    addDtsCase(cases, "dts_ibp", v);

    v = {5, 5, 5, 5, 10, 10, 15};
    addDtsCase(cases, "dts_repeated_pts", v);
    v = {0, 0, 40, 40, 80};
    addDtsCase(cases, "dts_zero_pts", v);
    v = {1000, 1080, 1040, 1160, 1120, 1240, 1200, 1320, 1280};
    addDtsCase(cases, "dts_pyramid_short", v);

    for (int seed = 1; seed <= 4; ++seed) {
        Rng r(seed * 104729);
        std::vector<uint64_t> w;
        uint64_t p = 1000;
        for (int i = 0; i < 40; ++i) {
            p += r.range(1, 80);
            w.push_back(r.next() % 5 == 0 ? p - r.range(0, 40) : p);
        }
        addDtsCase(cases, "dts_random_" + std::to_string(seed), w);
    }
}

void ntpCases(Json::Value &cases) {
    uint64_t base_ms = 1700000000000ULL;
    addNtpCase(cases, "ntp_normal_90k", {{true, 90000, base_ms, 0}, {false, 90000, 0, 90000}, {false, 93600, 0, 90000},
                                         {false, 97200, 0, 90000}, {false, 90000, 0, 90000}});
    addNtpCase(cases, "ntp_audio_48k", {{true, 48000, base_ms, 0}, {false, 49024, 0, 48000}, {false, 50048, 0, 48000}, {false, 49024, 0, 48000}});
    addNtpCase(cases, "ntp_out_of_order", {{true, 100000, base_ms, 0}, {false, 103600, 0, 90000}, {false, 100000, 0, 90000}, {false, 90000, 0, 90000}});
    addNtpCase(cases, "ntp_big_jump", {{true, 100000, base_ms, 0}, {false, 5100000, 0, 90000}, {false, 5103600, 0, 90000}});
    addNtpCase(cases, "ntp_overflow", {{true, 4294960000u, base_ms, 0}, {false, 4294965000u, 0, 90000}, {false, 100, 0, 90000}, {false, 3700, 0, 90000}});
    addNtpCase(cases, "ntp_overflow_reorder", {{true, 1000, base_ms, 0}, {false, 4294967000u, 0, 90000}, {false, 2000, 0, 90000}});
    addNtpCase(cases, "ntp_big_backward", {{true, 5000000, base_ms, 0}, {false, 100000, 0, 90000}, {false, 5003600, 0, 90000}});
    addNtpCase(cases, "ntp_invalid_sr_ignored", {{true, 0, base_ms, 0}, {true, 90000, 0, 0}, {true, 90000, base_ms, 0}, {false, 91800, 0, 90000}});
    addNtpCase(cases, "ntp_update_sr", {{true, 90000, base_ms, 0}, {false, 93600, 0, 90000}, {true, 180000, base_ms + 2000, 0}, {false, 183600, 0, 90000}});
    addNtpCase(cases, "ntp_low_rate_8k", {{true, 8000, base_ms, 0}, {false, 8160, 0, 8000}, {false, 8320, 0, 8000}});
}

}  // namespace

int main() {
    toolkit::Logger::Instance().add(std::make_shared<NullChannel>());
    Json::Value cases(Json::arrayValue);
    stampCases(cases);
    deltaCases(cases);
    dtsCases(cases);
    ntpCases(cases);

    Json::Value root;
    root["probe"] = "media/stamp";
    root["upstream"] = "ZLMediaKit/src/Common/Stamp.h, ZLMediaKit/src/Common/Stamp.cpp";
    root["cases"] = cases;
    std::cout << root.toStyledString();
    return 0;
}
