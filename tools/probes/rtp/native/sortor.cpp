/*
 * ZLM-39 RTP 排序探针：用上游 Rtsp/RtpReceiver.h 的 PacketSortor<uint16_t, uint16_t>，
 * 对一批固定的 seq 序列逐个输入，记录输出顺序、抖动缓冲大小和最后 flush 后的输出。
 *
 * 每个用例：
 *   input：{"params":[max_buffer_size, max_buffer_ms, max_distance]（可省略，默认 1024/1000/256）,
 *           "seqs":[...]}，seqs 里的 -1 表示 flush，-2 表示 clear
 *   expect：{"outs":[每次输入后新输出的 seq 列表], "jitter":[每次输入后的抖动缓冲大小],
 *            "all":[全部输出的 seq]}
 * 不含依赖真实时间的路径（max_buffer_ms 超时），那部分在 Go 测试里用假时钟验证。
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

// 固定种子的线性同余随机数，保证每次生成同一批序列。
struct Rng {
    uint64_t s;
    explicit Rng(uint64_t seed) : s(seed) {}
    uint32_t next() {
        s = s * 6364136223846793005ULL + 1442695040888963407ULL;
        return (uint32_t)(s >> 33);
    }
    int range(int lo, int hi) { return lo + (int)(next() % (uint32_t)(hi - lo + 1)); }
};

// runCase 把一个 seq 序列喂给排序器，把每一步的输出写进 cases。
void runCase(Json::Value &cases, const std::string &name, const std::vector<int> &seqs, int buf = -1, int ms = -1, int dist = -1) {
    PacketSortor<uint16_t, uint16_t> sortor;
    if (buf >= 0) {
        sortor.setParams(buf, ms, dist);
    }
    std::vector<uint16_t> pending;
    sortor.setOnSort([&](uint16_t seq, uint16_t) { pending.push_back(seq); });

    Json::Value outs(Json::arrayValue), jitter(Json::arrayValue), all(Json::arrayValue), in(Json::arrayValue);
    for (int s : seqs) {
        pending.clear();
        if (s == -1) {
            sortor.flush();
        } else if (s == -2) {
            sortor.clear();
        } else {
            sortor.sortPacket((uint16_t)s, (uint16_t)s);
        }
        Json::Value step(Json::arrayValue);
        for (auto v : pending) {
            step.append(v);
            all.append(v);
        }
        outs.append(step);
        jitter.append((Json::UInt64)sortor.getJitterSize());
        in.append(s);
    }
    Json::Value c, input, expect;
    c["name"] = name;
    if (buf >= 0) {
        Json::Value p(Json::arrayValue);
        p.append(buf);
        p.append(ms);
        p.append(dist);
        input["params"] = p;
    }
    input["seqs"] = in;
    expect["outs"] = outs;
    expect["jitter"] = jitter;
    expect["all"] = all;
    c["input"] = input;
    c["expect"] = expect;
    cases.append(c);
}

std::vector<int> range(int from, int to) {
    std::vector<int> v;
    for (int i = from; i <= to; ++i) v.push_back(i & 0xFFFF);
    return v;
}

// 上游 test_sortor.cpp 里那段真实抓取的 seq 记录（只取有乱序和缺口的前半段，足够覆盖其中的跳变和补发）。
std::vector<int> realSeqs() {
    std::vector<int> v = range(15125, 15175);
    for (int i = 15289; i <= 15322; ++i) v.push_back(i);
    for (int i = 15176; i <= 15186; ++i) v.push_back(i);
    for (int i = 15190; i <= 15239; ++i) v.push_back(i);
    for (int i = 15323; i <= 15438; ++i) v.push_back(i);
    for (int i = 15240; i <= 15249; ++i) v.push_back(i);
    v.push_back(15251);
    for (int i = 15254; i <= 15288; ++i) v.push_back(i);
    for (int i = 15439; i <= 15700; ++i) v.push_back(i);
    v.push_back(-1);
    return v;
}

// randomCase 模拟 test_rand：连续倒序、回环、丢包、重复，用固定种子。
std::vector<int> randomSeqs(int seed, int base, bool loss, bool dup) {
    Rng r(seed * 104729);
    std::vector<int> v;
    for (int i = 0; i < 600;) {
        int count = 1 + r.next() % 10;
        for (int j = i + count; j >= i; --j) {
            int seq = (base + j) & 0xFFFF;
            if (loss && r.next() % 20 == 0) continue;
            v.push_back(seq);
            if (dup && r.next() % 20 == 0) v.push_back(seq);
        }
        i += count + 1;
    }
    v.push_back(-1);
    return v;
}

void buildCases(Json::Value &cases) {
    runCase(cases, "in_order", range(100, 140));
    runCase(cases, "starts_at_zero", range(0, 40));
    runCase(cases, "swap_pairs", {10, 12, 11, 14, 13, 16, 15, 17, -1});
    runCase(cases, "reverse_burst", {10, 15, 14, 13, 12, 11, 16, 17});
    runCase(cases, "duplicates", {10, 11, 11, 12, 10, 13, 13, 14, -1});
    runCase(cases, "gap_then_flush", {10, 11, 20, 21, 22, -1});
    runCase(cases, "gap_never_filled", [] {
        std::vector<int> v = {10, 11};
        for (int i = 15; i < 400; ++i) v.push_back(i);
        v.push_back(-1);
        return v;
    }());
    runCase(cases, "gap_filled_late", {10, 11, 13, 14, 15, 12, 16, 17});
    runCase(cases, "wrap_in_order", range(65500, 65500 + 80));
    runCase(cases, "wrap_reorder", {65534, 65535, 1, 0, 2, 4, 3, 5, -1});
    runCase(cases, "wrap_loss_ffff", {65533, 65534, 0, 1, 2, 3, -1});
    runCase(cases, "wrap_loss_zero", {65533, 65534, 65535, 1, 2, 3, -1});
    runCase(cases, "wrap_late_old_packet", {65530, 65531, 65532, 1, 0, 65533, 65534, 65535, 2, -1});
    runCase(cases, "seq_reset_small", [] {
        std::vector<int> v = range(5000, 5020);
        for (int i = 100; i < 140; ++i) v.push_back(i);
        v.push_back(-1);
        return v;
    }());
    runCase(cases, "seq_reset_big_jump_forward", [] {
        std::vector<int> v = range(100, 120);
        for (int i = 30000; i < 30030; ++i) v.push_back(i);
        v.push_back(-1);
        return v;
    }());
    runCase(cases, "backward_within_distance", {1000, 1001, 1002, 990, 991, 1003, 1004, -1});
    runCase(cases, "backward_many_triggers_flush", [] {
        std::vector<int> v = range(2000, 2010);
        for (int i = 1000; i < 1400; ++i) v.push_back(i);
        v.push_back(-1);
        return v;
    }());
    runCase(cases, "clear_midway", {10, 11, 13, -2, 100, 101, 103, 102, -1});
    runCase(cases, "flush_empty", {-1, 5, 6, -1, -1});
    runCase(cases, "small_buffer_params", {10, 12, 13, 14, 15, 16, 17, 18, 19, 20, -1}, 4, 100000, 256);
    runCase(cases, "small_distance_params", {10, 11, 20, 21, 13, 14, -1}, 1024, 100000, 5);
    runCase(cases, "tiny_distance_wrap", {65530, 65531, 3, 4, 65532, 0, 1, -1}, 1024, 100000, 8);
    runCase(cases, "zero_buffer_params", {10, 12, 11, 13, -1}, 0, 100000, 256);
    runCase(cases, "zero_distance_params", {10, 12, 11, 13, -1}, 1024, 100000, 0);
    runCase(cases, "real_capture", realSeqs());
    for (int seed = 1; seed <= 8; ++seed) {
        runCase(cases, "random_wrap_" + std::to_string(seed), randomSeqs(seed, 0xFFFF - 300, seed % 2 == 0, seed % 3 == 0));
    }
    for (int seed = 9; seed <= 14; ++seed) {
        runCase(cases, "random_plain_" + std::to_string(seed), randomSeqs(seed, 1000, true, true));
    }
    runCase(cases, "random_small_window", randomSeqs(21, 65400, true, true), 8, 100000, 16);
}

}  // namespace

int main() {
    toolkit::Logger::Instance().add(std::make_shared<NullChannel>());
    Json::Value cases(Json::arrayValue);
    buildCases(cases);

    Json::Value root;
    root["probe"] = "rtp/sortor";
    root["upstream"] = "ZLMediaKit/src/Rtsp/RtpReceiver.h";
    root["cases"] = cases;
    std::cout << root.toStyledString();
    return 0;
}
