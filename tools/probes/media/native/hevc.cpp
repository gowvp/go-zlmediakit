/*
 * ZLM-53 H.265 VPS/SPS 解析探针：调用上游 ext-codec/H265.cpp 的
 * getHEVCInfo(const string &vps, const string &sps, int &w, int &h, float &fps)。
 *
 * 用例由探针合成：用位写入器按语法拼出 VPS 和 SPS（各种子层数、裁剪、色度格式、缩放列表、PCM、短期与长期参考、
 * VUI 时序、每个字段的边界值），再对种子做逐字节截断、单比特翻转，加固定种子的随机字节，以及真实编码器（libx265）
 * 生成的 VPS/SPS。
 *
 * 说明：合成的参数集默认按标准语法书写（ptl_extra 为假）；另有多写 8 位 general_level_idc 的变体（ptl_extra 为真）
 * 作为非标准输入。期望值一律取上游的实际返回值。
 *
 * input：
 *   vps_hex、sps_hex   VPS、SPS 的字节（含 2 字节 NAL 头），十六进制；vps_hex 可以为空
 * expect：
 *   ok                 getHEVCInfo 的返回值
 *   width、height      解析出的宽高（失败时保持调用前的 0）
 *   fps_bits_hex       帧率 float 的位型（8 位十六进制）
 */

#include <json/json.h>

#include <cstdint>
#include <cstring>
#include <algorithm>
#include <iostream>
#include <string>
#include <tuple>
#include <vector>

namespace mediakit {
bool getHEVCInfo(const std::string &strVps, const std::string &strSps, int &iVideoWidth, int &iVideoHeight, float &iVideoFps);
}

namespace {

// BitWriter 按位写入比特流，并提供 ue(v)、se(v)。
class BitWriter {
public:
    // put 写入 n 位（高位在前）。
    void put(uint64_t v, int n) {
        for (int i = n - 1; i >= 0; --i) bit((v >> i) & 1);
    }
    // bit 写入 1 位。
    void bit(int b) {
        if (nbits_ % 8 == 0) buf_.push_back(0);
        if (b) buf_.back() |= static_cast<uint8_t>(0x80 >> (nbits_ % 8));
        ++nbits_;
    }
    // ue 写入无符号指数哥伦布码。
    void ue(uint64_t v) {
        uint64_t x = v + 1;
        int len = 0;
        while ((x >> len) > 1) ++len;
        put(0, len);
        put(x, len + 1);
    }
    // se 写入有符号指数哥伦布码。
    void se(int64_t v) { ue(v > 0 ? static_cast<uint64_t>(v) * 2 - 1 : static_cast<uint64_t>(-v) * 2); }
    // finish 写入 RBSP 结束位并补齐字节。
    std::string finish(bool trailing = true) {
        if (trailing) {
            bit(1);
            while (nbits_ % 8) bit(0);
        }
        return std::string(buf_.begin(), buf_.end());
    }

private:
    std::vector<uint8_t> buf_;
    size_t nbits_ = 0;
};

// PtlSub 是一个子层的 profile/level 是否存在。
struct PtlSub {
    PtlSub(bool p = false, bool l = false) : profile(p), level(l) {}
    bool profile;
    bool level;
};

// writePtl 写入 profile_tier_level；ptl_extra 为真时在 general_level_idc 后多写 8 位（非标准变体）。
void writePtl(BitWriter &w, int max_sub_layers_minus1, const std::vector<PtlSub> &subs, bool ptl_extra) {
    w.put(0, 2);
    w.put(0, 1);
    w.put(1, 5);
    w.put(0x60000000u, 32);
    w.put(0x9, 4);
    w.put(0, 43);
    w.put(0, 1);
    w.put(93, 8);  // general_level_idc
    if (ptl_extra) w.put(0, 8);
    for (int i = 0; i < max_sub_layers_minus1; ++i) {
        PtlSub s = i < static_cast<int>(subs.size()) ? subs[i] : PtlSub();
        w.put(s.profile, 1);
        w.put(s.level, 1);
    }
    if (max_sub_layers_minus1 > 0) {
        for (int i = max_sub_layers_minus1; i < 8; ++i) w.put(0, 2);
    }
    for (int i = 0; i < max_sub_layers_minus1; ++i) {
        PtlSub s = i < static_cast<int>(subs.size()) ? subs[i] : PtlSub();
        if (s.profile) w.put(0, 88);
        if (s.level) w.put(90, 8);
    }
}

// VpsParams 是 VPS 的可变字段。
struct VpsParams {
    uint64_t max_sub_layers_minus1 = 0;
    std::vector<PtlSub> subs;
    bool ptl_extra = false;
    bool ordering_present = true;
    uint64_t max_layer_id = 0;
    uint64_t num_layer_sets_minus1 = 0;
    bool timing = true;
    uint32_t num_units = 1;
    uint32_t time_scale = 25;
    bool trailing = true;
};

// buildVps 拼出带 2 字节 NAL 头的 VPS。
std::string buildVps(const VpsParams &p) {
    BitWriter w;
    w.put(0, 4);
    w.put(3, 2);
    w.put(0, 6);
    w.put(p.max_sub_layers_minus1, 3);
    w.put(1, 1);
    w.put(0xffff, 16);
    writePtl(w, static_cast<int>(p.max_sub_layers_minus1 & 7), p.subs, p.ptl_extra);
    w.put(p.ordering_present, 1);
    uint64_t start = p.ordering_present ? 0 : p.max_sub_layers_minus1;
    for (uint64_t i = start; i <= p.max_sub_layers_minus1; ++i) {
        w.ue(4);
        w.ue(2);
        w.ue(0);
    }
    w.put(p.max_layer_id, 6);
    w.ue(p.num_layer_sets_minus1);
    for (uint64_t i = 1; i <= p.num_layer_sets_minus1 && i < 2000; ++i)
        for (uint64_t j = 0; j <= p.max_layer_id; ++j) w.put(j == 0, 1);
    w.put(p.timing, 1);
    if (p.timing) {
        w.put(p.num_units, 32);
        w.put(p.time_scale, 32);
    }
    return std::string("\x40\x01", 2) + w.finish(p.trailing);
}

// SpsParams 是 SPS 的可变字段，默认值对应一个 320x240 的常见配置。
struct SpsParams {
    uint64_t max_sub_layers_minus1 = 0;
    std::vector<PtlSub> subs;
    bool ptl_extra = false;
    uint64_t sps_id = 0;
    uint64_t chroma_format_idc = 1;
    bool separate_colour_plane = false;
    uint64_t width = 320;
    uint64_t height = 240;
    bool conf_window = false;
    uint64_t conf_l = 0, conf_r = 0, conf_t = 0, conf_b = 0;
    uint64_t bit_depth_luma_minus8 = 0;
    uint64_t bit_depth_chroma_minus8 = 0;
    uint64_t log2_max_poc_lsb_minus4 = 4;
    bool ordering_present = true;
    uint64_t log2_min_cb_minus3 = 0;
    uint64_t log2_diff_cb = 3;
    bool scaling_enabled = false;
    bool scaling_data = false;
    std::vector<int> scaling_pred_mode;  // 每个矩阵的 pred_mode_flag（0 表示预测，1 表示显式）
    bool pcm = false;
    uint64_t num_st_rps = 0;
    std::vector<uint64_t> st_neg, st_pos;
    bool st_inter_first = false;      // 第 2 个及以后的集合使用 inter_ref_pic_set_prediction
    uint64_t st_inter_cnt_used = 1;   // inter 预测时每个 used_by_curr_pic_flag 取值模式
    bool long_term = false;
    uint64_t num_long_term = 0;
    bool vui = false;
    bool vui_aspect = false;
    uint64_t aspect_idc = 1;
    bool vui_overscan = false;
    bool vui_signal = false;
    bool vui_colour = false;
    bool vui_chroma_loc = false;
    bool vui_default_window = false;
    bool vui_timing = false;
    uint32_t vui_num_units = 1;
    uint32_t vui_time_scale = 30;
    bool trailing = true;
};

// writeScalingList 写入 scaling_list_data。
void writeScalingList(BitWriter &w, const SpsParams &p) {
    size_t idx = 0;
    for (int size_id = 0; size_id < 4; ++size_id) {
        for (int matrix_id = 0; matrix_id < (size_id == 3 ? 2 : 6); ++matrix_id) {
            int mode = idx < p.scaling_pred_mode.size() ? p.scaling_pred_mode[idx] : 0;
            ++idx;
            w.put(mode, 1);
            if (!mode) {
                w.ue(0);
            } else {
                int coef = std::min(64, 1 << (4 + (size_id << 1)));
                if (size_id > 1) w.se(0);
                for (int i = 0; i < coef; ++i) w.se(i % 3 - 1);
            }
        }
    }
}

// writeStRps 写入 num_short_term_ref_pic_sets 个集合。
void writeStRps(BitWriter &w, const SpsParams &p) {
    uint64_t prev = 0;
    for (uint64_t i = 0; i < p.num_st_rps; ++i) {
        bool inter = i != 0 && p.st_inter_first;
        if (i != 0) w.put(inter, 1);
        if (inter) {
            w.put(0, 1);
            w.ue(0);
            uint64_t n = prev + 1;
            uint64_t cnt = 0;
            for (uint64_t j = 0; j < n; ++j) {
                bool used = (j % 2) == (p.st_inter_cnt_used & 1);
                w.put(used, 1);
                if (!used) {
                    w.put(j % 3 == 0, 1);
                    if (j % 3 == 0) ++cnt;
                } else {
                    ++cnt;
                }
            }
            prev = cnt;
        } else {
            uint64_t neg = i < p.st_neg.size() ? p.st_neg[i] : 1;
            uint64_t pos = i < p.st_pos.size() ? p.st_pos[i] : 0;
            w.ue(neg);
            w.ue(pos);
            for (uint64_t j = 0; j < neg; ++j) {
                w.ue(0);
                w.put(1, 1);
            }
            for (uint64_t j = 0; j < pos; ++j) {
                w.ue(0);
                w.put(1, 1);
            }
            prev = neg + pos;
        }
    }
}

// writeHevcVui 写入 VUI。
void writeHevcVui(BitWriter &w, const SpsParams &p) {
    w.put(p.vui, 1);
    if (!p.vui) return;
    w.put(p.vui_aspect, 1);
    if (p.vui_aspect) {
        w.put(p.aspect_idc, 8);
        if (p.aspect_idc == 255) w.put(0x00010001, 32);
    }
    w.put(p.vui_overscan, 1);
    if (p.vui_overscan) w.put(0, 1);
    w.put(p.vui_signal, 1);
    if (p.vui_signal) {
        w.put(5, 3);
        w.put(0, 1);
        w.put(p.vui_colour, 1);
        if (p.vui_colour) w.put(0x010101, 24);
    }
    w.put(p.vui_chroma_loc, 1);
    if (p.vui_chroma_loc) {
        w.ue(0);
        w.ue(0);
    }
    w.put(0, 3);
    w.put(p.vui_default_window, 1);
    if (p.vui_default_window) {
        w.ue(0);
        w.ue(0);
        w.ue(0);
        w.ue(0);
    }
    w.put(p.vui_timing, 1);
    if (p.vui_timing) {
        w.put(p.vui_num_units, 32);
        w.put(p.vui_time_scale, 32);
    }
}

// buildSps 拼出带 2 字节 NAL 头的 SPS。
std::string buildSps(const SpsParams &p) {
    BitWriter w;
    w.put(0, 4);
    w.put(p.max_sub_layers_minus1, 3);
    w.put(1, 1);
    writePtl(w, static_cast<int>(p.max_sub_layers_minus1 & 7), p.subs, p.ptl_extra);
    w.ue(p.sps_id);
    w.ue(p.chroma_format_idc);
    if (p.chroma_format_idc == 3) w.put(p.separate_colour_plane, 1);
    w.ue(p.width);
    w.ue(p.height);
    w.put(p.conf_window, 1);
    if (p.conf_window) {
        w.ue(p.conf_l);
        w.ue(p.conf_r);
        w.ue(p.conf_t);
        w.ue(p.conf_b);
    }
    w.ue(p.bit_depth_luma_minus8);
    w.ue(p.bit_depth_chroma_minus8);
    w.ue(p.log2_max_poc_lsb_minus4);
    w.put(p.ordering_present, 1);
    uint64_t start = p.ordering_present ? 0 : p.max_sub_layers_minus1;
    for (uint64_t i = start; i <= p.max_sub_layers_minus1; ++i) {
        w.ue(4);
        w.ue(2);
        w.ue(0);
    }
    w.ue(p.log2_min_cb_minus3);
    w.ue(p.log2_diff_cb);
    w.ue(0);
    w.ue(2);
    w.ue(1);
    w.ue(1);
    w.put(p.scaling_enabled, 1);
    if (p.scaling_enabled) {
        w.put(p.scaling_data, 1);
        if (p.scaling_data) writeScalingList(w, p);
    }
    w.put(1, 1);
    w.put(1, 1);
    w.put(p.pcm, 1);
    if (p.pcm) {
        w.put(7, 4);
        w.put(7, 4);
        w.ue(0);
        w.ue(2);
        w.put(1, 1);
    }
    w.ue(p.num_st_rps);
    writeStRps(w, p);
    w.put(p.long_term, 1);
    if (p.long_term) {
        w.ue(p.num_long_term);
        for (uint64_t i = 0; i < p.num_long_term && i < 100; ++i) {
            w.put(0, static_cast<int>(p.log2_max_poc_lsb_minus4 + 4) > 32 ? 32 : static_cast<int>(p.log2_max_poc_lsb_minus4 + 4));
            w.put(1, 1);
        }
    }
    w.put(1, 1);
    w.put(1, 1);
    writeHevcVui(w, p);
    return std::string("\x42\x01", 2) + w.finish(p.trailing);
}

// toHex 把字节串写成小写十六进制。
std::string toHex(const std::string &s) {
    static const char *kHex = "0123456789abcdef";
    std::string out;
    for (unsigned char c : s) {
        out.push_back(kHex[c >> 4]);
        out.push_back(kHex[c & 0x0f]);
    }
    return out;
}

// floatBitsHex 返回 float 位型的 8 位十六进制。
std::string floatBitsHex(float f) {
    uint32_t b;
    std::memcpy(&b, &f, sizeof(b));
    static const char *kHex = "0123456789abcdef";
    std::string out(8, '0');
    for (int i = 7; i >= 0; --i) {
        out[i] = kHex[b & 0xf];
        b >>= 4;
    }
    return out;
}

// Rng 是固定种子的 xorshift64*，保证每次运行输出一致。
struct Rng {
    uint64_t s;
    uint64_t next() {
        s ^= s >> 12;
        s ^= s << 25;
        s ^= s >> 27;
        return s * 2685821657736338717ULL;
    }
};

Json::Value cases(Json::arrayValue);
int counter = 0;

// add 登记一条用例：调用上游函数得到期望值。
void add(const std::string &label, const std::string &vps, const std::string &sps) {
    int w = 0, h = 0;
    float fps = 0;
    bool ok = mediakit::getHEVCInfo(vps, sps, w, h, fps);
    Json::Value c;
    c["name"] = label + "_" + std::to_string(counter++);
    c["input"]["vps_hex"] = toHex(vps);
    c["input"]["sps_hex"] = toHex(sps);
    c["expect"]["ok"] = ok;
    c["expect"]["width"] = w;
    c["expect"]["height"] = h;
    c["expect"]["fps_bits_hex"] = floatBitsHex(fps);
    cases.append(c);
}

// fromHex 把十六进制文字转成字节串。
std::string fromHex(const std::string &h) {
    std::string raw;
    for (size_t i = 0; i + 1 < h.size(); i += 2) raw.push_back(static_cast<char>(std::stoi(h.substr(i, 2), nullptr, 16)));
    return raw;
}

// addMutations 对 SPS 逐字节截断、单比特翻转（VPS 保持不变），再对 VPS 做同样的处理（SPS 保持不变）。
void addMutations(const std::string &label, const std::string &vps, const std::string &sps, Rng &rng, int flips) {
    for (size_t n = 0; n <= sps.size(); ++n) add(label + "_sps_trunc", vps, sps.substr(0, n));
    for (int i = 0; i < flips; ++i) {
        std::string m = sps;
        size_t pos = 2 + rng.next() % (m.size() - 2);
        m[pos] = static_cast<char>(m[pos] ^ (1 << (rng.next() % 8)));
        add(label + "_sps_flip", vps, m);
    }
    for (size_t n = 0; n <= vps.size(); ++n) add(label + "_vps_trunc", vps.substr(0, n), sps);
    for (int i = 0; i < flips; ++i) {
        std::string m = vps;
        size_t pos = 2 + rng.next() % (m.size() - 2);
        m[pos] = static_cast<char>(m[pos] ^ (1 << (rng.next() % 8)));
        add(label + "_vps_flip", m, sps);
    }
}

// addExplicit 登记手工设计的边界用例。
void addExplicit() {
    std::string vps = buildVps(VpsParams());
    SpsParams base;
    add("default", vps, buildSps(base));
    for (bool extra : {true, false}) {
        SpsParams q;
        q.ptl_extra = extra;
        VpsParams v;
        v.ptl_extra = extra;
        add(extra ? "ptl_extra" : "ptl_std", buildVps(v), buildSps(q));
    }
    for (auto wh : std::vector<std::pair<uint64_t, uint64_t>>{{176, 144}, {320, 240}, {640, 360}, {1280, 720}, {1920, 1088}, {3840, 2160}, {8192, 4320}, {1, 1}, {16, 16}, {0, 0}, {0, 100}, {100, 0}}) {
        SpsParams q;
        q.width = wh.first;
        q.height = wh.second;
        add("size", vps, buildSps(q));
    }
    for (uint64_t cf : {0, 1, 2, 3, 4}) {
        SpsParams q;
        q.chroma_format_idc = cf;
        q.conf_window = true;
        q.width = 1920;
        q.height = 1088;
        q.conf_b = 4;
        q.conf_r = 1;
        add("chroma_crop", vps, buildSps(q));
        q.separate_colour_plane = true;
        add("chroma_crop_sep", vps, buildSps(q));
    }
    for (uint64_t b : {0, 1, 100, 539, 540, 541, 1000}) {
        SpsParams q;
        q.chroma_format_idc = 1;
        q.height = 1080;
        q.conf_window = true;
        q.conf_b = b;
        add("crop_bottom", vps, buildSps(q));
        SpsParams r = q;
        r.conf_b = 0;
        r.width = 1920;
        r.conf_r = b;
        add("crop_right", vps, buildSps(r));
    }
    for (uint64_t id : {0, 15, 16, 100}) {
        SpsParams q;
        q.sps_id = id;
        add("sps_id", vps, buildSps(q));
    }
    for (uint64_t d : {0, 2, 8, 9, 100}) {
        SpsParams q;
        q.bit_depth_luma_minus8 = d;
        add("depth_luma", vps, buildSps(q));
        SpsParams r;
        r.bit_depth_chroma_minus8 = d;
        add("depth_chroma", vps, buildSps(r));
    }
    for (uint64_t v : {0, 4, 12, 13, 100}) {
        SpsParams q;
        q.log2_max_poc_lsb_minus4 = v;
        add("poc_lsb", vps, buildSps(q));
    }
    for (uint64_t v : {0, 3, 4, 100}) {
        SpsParams q;
        q.log2_min_cb_minus3 = v;
        add("cb_min", vps, buildSps(q));
        SpsParams r;
        r.log2_diff_cb = v;
        add("cb_diff", vps, buildSps(r));
    }
    for (uint64_t n : {0, 1, 2, 3, 6, 7}) {
        for (bool pad : {true, false}) {
            SpsParams q;
            q.max_sub_layers_minus1 = n;
            q.subs = {{true, true}, {false, true}, {true, false}, {false, false}, {true, true}, {true, true}};
            q.ordering_present = pad;
            VpsParams v;
            v.max_sub_layers_minus1 = n;
            v.subs = q.subs;
            v.ordering_present = pad;
            add("sub_layers", buildVps(v), buildSps(q));
        }
    }
    for (bool data : {false, true}) {
        SpsParams q;
        q.scaling_enabled = true;
        q.scaling_data = data;
        q.scaling_pred_mode = {1, 0, 1, 1, 0, 0, 1, 0, 1, 1, 0, 1, 0, 1, 1, 0, 0, 1, 1, 0};
        add("scaling", vps, buildSps(q));
    }
    {
        SpsParams q;
        q.pcm = true;
        add("pcm", vps, buildSps(q));
    }
    for (uint64_t n : {0, 1, 2, 5, 63, 64, 65, 1000}) {
        for (bool inter : {false, true}) {
            SpsParams q;
            q.num_st_rps = n;
            q.st_inter_first = inter;
            q.st_neg = {2, 3, 1, 4};
            q.st_pos = {1, 0, 2, 1};
            add("st_rps", vps, buildSps(q));
        }
    }
    for (uint64_t neg : {0, 1, 15, 16, 17}) {
        SpsParams q;
        q.num_st_rps = 1;
        q.st_neg = {neg};
        q.st_pos = {neg};
        add("st_rps_count", vps, buildSps(q));
    }
    for (uint64_t n : {0, 1, 32, 33, 1000}) {
        SpsParams q;
        q.long_term = true;
        q.num_long_term = n;
        add("long_term", vps, buildSps(q));
    }
    // VUI 与 VPS 的帧率组合。
    for (auto nt : std::vector<std::pair<uint32_t, uint32_t>>{{1, 25}, {1, 30}, {1001, 30000}, {0, 25}, {1, 0}, {0xffffffffu, 0xffffffffu}, {2, 3}}) {
        for (bool vpsTiming : {true, false}) {
            VpsParams v;
            v.timing = vpsTiming;
            v.num_units = nt.first;
            v.time_scale = nt.second;
            SpsParams q;
            q.vui = true;
            q.vui_timing = true;
            q.vui_num_units = nt.first == 1 ? 1001 : 1;
            q.vui_time_scale = nt.second == 25 ? 24000 : 60;
            add("fps_vps_vui", buildVps(v), buildSps(q));
            q.vui_aspect = true;
            q.aspect_idc = 255;
            q.vui_overscan = true;
            q.vui_signal = true;
            q.vui_colour = true;
            q.vui_chroma_loc = true;
            q.vui_default_window = true;
            add("vui_all", buildVps(v), buildSps(q));
        }
    }
    {
        SpsParams q;
        q.vui = true;
        add("vui_empty", vps, buildSps(q));
        q.vui_aspect = true;
        add("vui_aspect", vps, buildSps(q));
        q.aspect_idc = 255;
        add("vui_aspect255", vps, buildSps(q));
    }
    // VPS 参数：子层上限、层集合、没有结束位、timing 缺失。
    for (uint64_t n : {0, 6, 7}) {
        VpsParams v;
        v.max_sub_layers_minus1 = n;
        add("vps_sub_layers", buildVps(v), buildSps(base));
    }
    for (uint64_t ls : {0, 1, 5, 1023, 1024, 100000}) {
        VpsParams v;
        v.num_layer_sets_minus1 = ls;
        v.max_layer_id = 3;
        add("vps_layer_sets", buildVps(v), buildSps(base));
    }
    for (uint64_t lid : {0, 1, 63}) {
        VpsParams v;
        v.max_layer_id = lid;
        v.num_layer_sets_minus1 = 2;
        add("vps_layer_id", buildVps(v), buildSps(base));
    }
    {
        VpsParams v;
        v.trailing = false;
        add("vps_no_trailing", buildVps(v), buildSps(base));
        SpsParams q;
        q.trailing = false;
        add("sps_no_trailing", vps, buildSps(q));
    }
    // 长度边界与空 VPS。
    std::string sps = buildSps(base);
    add("vps_empty", "", sps);
    add("vps_len1", vps.substr(0, 1), sps);
    add("vps_len2", vps.substr(0, 2), sps);
    add("vps_len3", vps.substr(0, 3), sps);
    add("sps_empty", vps, "");
    add("sps_len2", vps, sps.substr(0, 2));
    add("sps_len3", vps, sps.substr(0, 3));
    add("both_empty", "", "");
    add("vps_garbage_sps_ok", std::string("\x40\x01\xff\xff\xff\xff\xff\xff\xff\xff", 10), sps);
}

}  // namespace

int main() {
    addExplicit();
    Rng rng{0x2545f4914f6cdd1dULL};
    std::vector<std::tuple<std::string, std::string, std::string>> seeds;
    seeds.emplace_back("seed_default", buildVps(VpsParams()), buildSps(SpsParams()));
    {
        VpsParams v;
        v.max_sub_layers_minus1 = 2;
        v.subs = {{true, true}, {false, true}};
        SpsParams q;
        q.max_sub_layers_minus1 = 2;
        q.subs = v.subs;
        q.vui = true;
        q.vui_timing = true;
        q.conf_window = true;
        q.conf_b = 4;
        q.height = 1088;
        q.width = 1920;
        seeds.emplace_back("seed_layers_vui", buildVps(v), buildSps(q));
    }
    {
        SpsParams q;
        q.scaling_enabled = true;
        q.scaling_data = true;
        q.scaling_pred_mode = {1, 0, 1, 1, 0, 0, 1, 0, 1, 1, 0, 1, 0, 1, 1, 0, 0, 1, 1, 0};
        q.pcm = true;
        q.num_st_rps = 3;
        q.st_inter_first = true;
        q.st_neg = {2, 3, 1};
        q.st_pos = {1, 0, 2};
        q.long_term = true;
        q.num_long_term = 2;
        q.vui = true;
        q.vui_aspect = true;
        q.vui_timing = true;
        seeds.emplace_back("seed_full", buildVps(VpsParams()), buildSps(q));
    }
    for (auto &s : seeds) addMutations(std::get<0>(s), std::get<1>(s), std::get<2>(s), rng, 40);
    // 真实编码器（libx265）生成的 VPS/SPS。
    const std::vector<std::tuple<std::string, std::string, std::string>> real = {
        {"100x50", "40010c01ffff01600000030090000003000003001eba0240", "42010101600000030090000003000003001ea03881073c465ba4a4c2f0168080000003008000000c84"},
        {"1280x720", "40010c01ffff01600000030090000003000003005dba0240", "42010101600000030090000003000003005da00280802d165ba4a4c2f0168080000003008000000c84"},
        {"176x144", "40010c01ffff01600000030090000003000003003cba0240", "42010101600000030090000003000003003ca0162024596e92930bc05a020000030002000003003210"},
        {"1920x1080", "40010c01ffff016000000300900000030000030078ba0240", "420101016000000300900000030000030078a003c0801107cb96e92930bc05a02000000300200000030321"},
        {"320x240", "40010c01ffff01600000030090000003000003003cba0240", "42010101600000030090000003000003003ca00a080f165ba4a4c2f0168080000003008000000c84"},
        {"640x360", "40010c01ffff01600000030090000003000003003fba0240", "42010101600000030090000003000003003fa005020171f2e5ba4a4c2f016808000003000800000300c840"},
        {"yuv420p10le", "40010c01ffff02200000030090000003000003003c959409", "42010102200000030090000003000003003ca00a080f136595952930bc05a02000000300200000030321"},
        {"yuv422p", "40010c01ffff0408000003009d0800000300003c959409", "4201010408000003009d0800000300003cb00a080f16595952930bc05a020000030002000003003210"},
        {"yuv444p", "40010c01ffff0408000003009e0800000300003c959409", "4201010408000003009e0800000300003c90014101e2cb2b2a5261780b4040000003004000000642"},
    };
    for (auto &r : real) {
        std::string v = fromHex(std::get<1>(r)), s = fromHex(std::get<2>(r));
        add("real_" + std::get<0>(r), v, s);
        addMutations("real_" + std::get<0>(r), v, s, rng, 15);
    }
    // 随机字节。
    for (int i = 0; i < 80; ++i) {
        size_t vl = 3 + rng.next() % 40, sl = 3 + rng.next() % 80;
        std::string v("\x40\x01", 2), s("\x42\x01", 2);
        for (size_t j = 2; j < vl; ++j) v.push_back(static_cast<char>(rng.next() >> 56));
        for (size_t j = 2; j < sl; ++j) s.push_back(static_cast<char>(rng.next() >> 56));
        add("random", v, s);
    }
    Json::Value root;
    root["probe"] = "media/hevc";
    root["upstream"] = "ZLMediaKit/ext-codec/H265.cpp getHEVCInfo";
    root["cases"] = cases;
    std::cout << root.toStyledString();
    return 0;
}
