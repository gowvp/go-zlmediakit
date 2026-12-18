/*
 * ZLM-53 H.264 SPS 解析探针：调用上游 ext-codec/H264.cpp 的 getAVCInfo(const string&, int&, int&, float&)。
 *
 * 用例由探针自己合成：用位写入器按语法拼出各种 SPS（典型分辨率、裁剪、隔行、高规格与缩放列表、VUI 时序、
 * 每个字段的边界值），再对一批种子做逐字节截断、单比特翻转，以及固定种子的随机字节。
 *
 * input：
 *   sps_hex     SPS 的字节（含 1 字节 NAL 头），十六进制
 *   pad_len     可选：把输入用 pad_byte 补到这个总长度（用来测 1 MiB 上限，不必把 1 MiB 写进金样）
 *   pad_byte    可选：补的字节值，默认 0
 * expect：
 *   ok          getAVCInfo 的返回值
 *   width、height   解析出的宽高（失败时保持调用前的 0）
 *   fps_bits_hex    帧率 float 的位型（8 位十六进制），避免十进制格式化带来的歧义
 */

#include <json/json.h>

#include <cstdint>
#include <cstring>
#include <iostream>
#include <string>
#include <vector>

namespace mediakit {
bool getAVCInfo(const std::string &strSps, int &iVideoWidth, int &iVideoHeight, float &iVideoFps);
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

// Params 是 SPS 的可变字段，默认值是一个常见的 Main 级 320x240。
struct Params {
    int profile = 77;
    int constraint = 0;
    int level = 30;
    uint64_t sps_id = 0;
    uint64_t chroma_format_idc = 1;
    bool separate_colour_plane = false;
    uint64_t bit_depth_luma_minus8 = 0;
    uint64_t bit_depth_chroma_minus8 = 0;
    bool scaling_matrix_present = false;
    std::vector<int> scaling_list_present;           // 每个列表是否存在
    std::vector<std::vector<int>> scaling_list_deltas;  // 每个存在的列表的 delta_scale 序列
    uint64_t log2_max_frame_num_minus4 = 0;
    uint64_t poc_type = 0;
    uint64_t log2_max_poc_lsb_minus4 = 0;
    uint64_t num_ref_frames_in_poc_cycle = 0;
    uint64_t max_num_ref_frames = 1;
    uint64_t width_mbs_minus1 = 19;
    uint64_t height_map_units_minus1 = 14;
    bool frame_mbs_only = true;
    bool mbaff = false;
    bool crop = false;
    uint64_t crop_l = 0, crop_r = 0, crop_t = 0, crop_b = 0;
    bool vui = false;
    bool aspect = false;
    uint64_t aspect_idc = 1;
    bool overscan = false;
    bool signal_type = false;
    bool colour_desc = false;
    bool chroma_loc = false;
    bool timing = false;
    uint32_t num_units = 1;
    uint32_t time_scale = 50;
    bool trailing = true;
};

// isHighProfile 判断 profile_idc 是否带 chroma_format_idc 等高规格字段（与上游判断一致）。
bool isHighProfile(int p) {
    return p == 100 || p == 110 || p == 122 || p == 244 || p == 44 || p == 83 || p == 86 || p == 118 || p == 128;
}

// writeScaling 写入缩放矩阵。
void writeScaling(BitWriter &w, const Params &p) {
    w.put(p.scaling_matrix_present, 1);
    if (!p.scaling_matrix_present) return;
    int cnt = p.chroma_format_idc != 3 ? 8 : 12;
    size_t di = 0;
    for (int i = 0; i < cnt; ++i) {
        bool present = i < static_cast<int>(p.scaling_list_present.size()) && p.scaling_list_present[i];
        w.put(present, 1);
        if (!present) continue;
        int sz = i < 6 ? 16 : 64;
        const std::vector<int> &d = di < p.scaling_list_deltas.size() ? p.scaling_list_deltas[di] : std::vector<int>();
        ++di;
        int next = 8;
        for (int j = 0; j < sz; ++j) {
            if (next == 0) break;  // 一旦 nextScale 为 0 后面不再写 delta
            int delta = j < static_cast<int>(d.size()) ? d[j] : 0;
            w.se(delta);
            next = (8 + delta + 256) % 256;
            // 与解析端的迭代保持一致：last 只在 next 非 0 时更新，这里只需要知道何时 next 为 0
            if (j == 0) { /* last 初始为 8 */ }
        }
    }
}

// writeVui 写入 VUI。
void writeVui(BitWriter &w, const Params &p) {
    w.put(p.vui, 1);
    if (!p.vui) return;
    w.put(p.aspect, 1);
    if (p.aspect) {
        w.put(p.aspect_idc, 8);
        if (p.aspect_idc == 255) w.put(0x00010001, 32);
    }
    w.put(p.overscan, 1);
    if (p.overscan) w.put(1, 1);
    w.put(p.signal_type, 1);
    if (p.signal_type) {
        w.put(5, 3);
        w.put(0, 1);
        w.put(p.colour_desc, 1);
        if (p.colour_desc) w.put(0x010101, 24);
    }
    w.put(p.chroma_loc, 1);
    if (p.chroma_loc) {
        w.ue(0);
        w.ue(0);
    }
    w.put(p.timing, 1);
    if (p.timing) {
        w.put(p.num_units, 32);
        w.put(p.time_scale, 32);
        w.put(1, 1);
    }
}

// build 按 Params 拼出带 NAL 头（0x67）的 SPS。
std::string build(const Params &p) {
    BitWriter w;
    w.put(p.profile, 8);
    w.put(p.constraint, 8);
    w.put(p.level, 8);
    w.ue(p.sps_id);
    if (isHighProfile(p.profile)) {
        w.ue(p.chroma_format_idc);
        if (p.chroma_format_idc == 3) w.put(p.separate_colour_plane, 1);
        w.ue(p.bit_depth_luma_minus8);
        w.ue(p.bit_depth_chroma_minus8);
        w.put(0, 1);
        writeScaling(w, p);
    }
    w.ue(p.log2_max_frame_num_minus4);
    w.ue(p.poc_type);
    if (p.poc_type == 0) {
        w.ue(p.log2_max_poc_lsb_minus4);
    } else if (p.poc_type == 1) {
        w.put(0, 1);
        w.se(0);
        w.se(0);
        w.ue(p.num_ref_frames_in_poc_cycle);
        for (uint64_t i = 0; i < p.num_ref_frames_in_poc_cycle; ++i) w.se(2);
    }
    w.ue(p.max_num_ref_frames);
    w.put(0, 1);
    w.ue(p.width_mbs_minus1);
    w.ue(p.height_map_units_minus1);
    w.put(p.frame_mbs_only, 1);
    if (!p.frame_mbs_only) w.put(p.mbaff, 1);
    w.put(1, 1);
    w.put(p.crop, 1);
    if (p.crop) {
        w.ue(p.crop_l);
        w.ue(p.crop_r);
        w.ue(p.crop_t);
        w.ue(p.crop_b);
    }
    writeVui(w, p);
    return std::string(1, 0x67) + w.finish(p.trailing);
}

// escape 在 00 00 0x（x<=3）之间插入 03，生成带防竞争字节的负载（NAL 头不处理）。
std::string escape(const std::string &nal) {
    std::string out(1, nal[0]);
    int zeros = 0;
    for (size_t i = 1; i < nal.size(); ++i) {
        unsigned char c = nal[i];
        if (zeros >= 2 && c <= 3) {
            out.push_back(3);
            zeros = 0;
        }
        out.push_back(static_cast<char>(c));
        zeros = c == 0 ? zeros + 1 : 0;
    }
    return out;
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
void add(const std::string &label, const std::string &sps, size_t pad_len = 0, int pad_byte = 0) {
    std::string input = sps;
    if (pad_len > input.size()) input.append(pad_len - input.size(), static_cast<char>(pad_byte));
    int w = 0, h = 0;
    float fps = 0;
    bool ok = mediakit::getAVCInfo(input, w, h, fps);
    Json::Value c;
    c["name"] = label + "_" + std::to_string(counter++);
    c["input"]["sps_hex"] = toHex(sps);
    if (pad_len) {
        c["input"]["pad_len"] = static_cast<Json::UInt64>(pad_len);
        c["input"]["pad_byte"] = pad_byte;
    }
    c["expect"]["ok"] = ok;
    c["expect"]["width"] = w;
    c["expect"]["height"] = h;
    c["expect"]["fps_bits_hex"] = floatBitsHex(fps);
    cases.append(c);
}

// addVariants 登记一组把 SPS 逐字节截断、单比特翻转的变体。
void addMutations(const std::string &label, const std::string &base, Rng &rng, int flips) {
    for (size_t n = 0; n <= base.size(); ++n) add(label + "_trunc", base.substr(0, n));
    for (int i = 0; i < flips; ++i) {
        std::string m = base;
        size_t pos = 1 + rng.next() % (m.size() - 1);
        m[pos] = static_cast<char>(m[pos] ^ (1 << (rng.next() % 8)));
        add(label + "_flip", m);
    }
}

// addExplicit 登记手工设计的边界用例。
void addExplicit() {
    Params p;
    add("default", build(p));
    for (auto wh : std::vector<std::pair<int, int>>{{10, 8}, {20, 15}, {40, 30}, {80, 45}, {120, 68}, {240, 135}, {1, 1}, {45, 36}}) {
        Params q;
        q.width_mbs_minus1 = wh.first - 1;
        q.height_map_units_minus1 = wh.second - 1;
        add("size", build(q));
    }
    Params c1080;
    c1080.profile = 100;
    c1080.width_mbs_minus1 = 119;
    c1080.height_map_units_minus1 = 67;
    c1080.crop = true;
    c1080.crop_b = 4;
    add("crop1080", build(c1080));
    c1080.crop_r = 1;
    c1080.crop_l = 1;
    c1080.crop_t = 1;
    add("crop_all", build(c1080));
    Params field;
    field.frame_mbs_only = false;
    field.width_mbs_minus1 = 44;
    field.height_map_units_minus1 = 17;
    add("interlaced", build(field));
    field.mbaff = true;
    field.crop = true;
    field.crop_b = 2;
    add("interlaced_crop", build(field));
    for (uint64_t cf : {0, 1, 2, 3, 4}) {
        Params q;
        q.profile = 100;
        q.chroma_format_idc = cf;
        q.crop = true;
        q.crop_r = 3;
        q.crop_b = 3;
        add("chroma", build(q));
        q.frame_mbs_only = false;
        add("chroma_field", build(q));
    }
    for (int prof : {66, 77, 88, 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135, 0, 255, 101, 99}) {
        Params q;
        q.profile = prof;
        add("profile", build(q));
    }
    for (uint64_t id : {0, 1, 31, 32, 255, 1000}) {
        Params q;
        q.sps_id = id;
        add("sps_id", build(q));
    }
    for (uint64_t d : {0, 1, 6, 7, 8, 100}) {
        Params q;
        q.profile = 110;
        q.bit_depth_luma_minus8 = d;
        add("depth_luma", build(q));
        Params r;
        r.profile = 110;
        r.bit_depth_chroma_minus8 = d;
        add("depth_chroma", build(r));
    }
    for (uint64_t v : {0, 11, 12, 13, 100}) {
        Params q;
        q.log2_max_frame_num_minus4 = v;
        add("log2_frame_num", build(q));
        Params r;
        r.log2_max_poc_lsb_minus4 = v;
        add("log2_poc_lsb", build(r));
    }
    for (uint64_t t : {0, 1, 2, 3, 4}) {
        Params q;
        q.poc_type = t;
        q.num_ref_frames_in_poc_cycle = 4;
        add("poc_type", build(q));
    }
    for (uint64_t n : {0, 1, 255, 256, 1000}) {
        Params q;
        q.poc_type = 1;
        q.num_ref_frames_in_poc_cycle = n;
        add("poc_cycle", build(q));
    }
    for (uint64_t n : {0, 1, 15, 16, 17, 100}) {
        Params q;
        q.max_num_ref_frames = n;
        add("ref_frames", build(q));
    }
    // 裁剪边界：等于画面、比画面少 1 个单位、远超画面。
    for (uint64_t b : {0, 1, 100, 119, 120, 121, 1000}) {
        Params q;
        q.crop = true;
        q.crop_b = b;
        add("crop_bottom", build(q));
        Params r;
        r.crop = true;
        r.crop_r = b;
        add("crop_right", build(r));
    }
    // 极大宽高（不应溢出）。
    for (uint64_t v : {65535ull, 65536ull, 0x7fffffffull, 0xfffffffeull}) {
        Params q;
        q.width_mbs_minus1 = v;
        add("huge_w", build(q));
        Params r;
        r.height_map_units_minus1 = v;
        add("huge_h", build(r));
        r.frame_mbs_only = false;
        add("huge_h_field", build(r));
    }
    // VUI：各子字段的组合与帧率。
    for (auto nt : std::vector<std::pair<uint32_t, uint32_t>>{{1, 50}, {1, 60}, {1001, 60000}, {1001, 30000}, {0, 50}, {1, 0}, {1, 1}, {0xffffffffu, 0xffffffffu}, {2, 3}, {1, 0xffffffffu}}) {
        Params q;
        q.vui = true;
        q.timing = true;
        q.num_units = nt.first;
        q.time_scale = nt.second;
        add("vui_timing", build(q));
        q.aspect = true;
        q.aspect_idc = 255;
        q.overscan = true;
        q.signal_type = true;
        q.colour_desc = true;
        q.chroma_loc = true;
        add("vui_all", build(q));
    }
    Params v2;
    v2.vui = true;
    add("vui_empty", build(v2));
    v2.aspect = true;
    add("vui_aspect", build(v2));
    v2.aspect_idc = 255;
    add("vui_aspect255", build(v2));
    // 缩放矩阵：列表存在、delta 让 nextScale 归零、delta 很大。
    Params sc;
    sc.profile = 100;
    sc.scaling_matrix_present = true;
    sc.scaling_list_present = {1, 0, 1, 0, 0, 0, 1, 1};
    sc.scaling_list_deltas = {std::vector<int>(16, 0), std::vector<int>(16, 1), std::vector<int>{-8}, std::vector<int>(64, -1)};
    add("scaling", build(sc));
    sc.chroma_format_idc = 3;
    sc.scaling_list_present = {1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1};
    sc.scaling_list_deltas.assign(12, std::vector<int>{3, -3, 100, -100, 127, -128});
    add("scaling444", build(sc));
    sc.vui = true;
    sc.timing = true;
    add("scaling444_vui", build(sc));
    // 防竞争字节：把一个含 00 00 0x 的 SPS 转义后解析。
    Params e;
    e.profile = 100;
    e.constraint = 0;
    e.level = 0;
    e.width_mbs_minus1 = 0;
    e.height_map_units_minus1 = 0;
    add("escape_raw", build(e));
    add("escape", escape(build(e)));
    Params e2;
    e2.profile = 66;
    e2.constraint = 0;
    e2.level = 0;
    e2.sps_id = 0;
    add("escape2", escape(build(e2)));
    // 长度上限与无结束位。
    add("no_trailing", build([] { Params q; q.trailing = false; return q; }()));
    std::string base = build(Params());
    add("pad_1MiB", base, 1048576, 0);
    add("pad_1MiB_plus1", base, 1048577, 0);
    add("pad_ff", base, 200, 0xff);
    add("len3", base.substr(0, 3));
    add("len4", base.substr(0, 4));
    add("len5", base.substr(0, 5));
    add("empty", "");
    add("nal_header_only", std::string(1, 0x67));
    add("wrong_nal_header", std::string(1, 0x00) + base.substr(1));
}

}  // namespace

int main() {
    addExplicit();
    Rng rng{0x9e3779b97f4a7c15ULL};
    // 种子：覆盖基线、高规格、缩放矩阵、VUI、裁剪、隔行、poc 类型 1。
    std::vector<std::pair<std::string, std::string>> seeds;
    seeds.push_back({"seed_main", build(Params())});
    {
        Params q;
        q.profile = 66;
        q.vui = true;
        q.timing = true;
        seeds.push_back({"seed_baseline_vui", build(q)});
    }
    {
        Params q;
        q.profile = 100;
        q.width_mbs_minus1 = 119;
        q.height_map_units_minus1 = 67;
        q.crop = true;
        q.crop_b = 4;
        q.vui = true;
        q.aspect = true;
        q.timing = true;
        q.num_units = 1;
        q.time_scale = 60;
        seeds.push_back({"seed_high_1080", build(q)});
    }
    {
        Params q;
        q.profile = 122;
        q.chroma_format_idc = 2;
        q.frame_mbs_only = false;
        q.poc_type = 1;
        q.num_ref_frames_in_poc_cycle = 2;
        q.crop = true;
        q.crop_b = 6;
        seeds.push_back({"seed_422_interlaced", build(q)});
    }
    {
        Params q;
        q.profile = 244;
        q.chroma_format_idc = 3;
        q.bit_depth_luma_minus8 = 2;
        q.bit_depth_chroma_minus8 = 4;
        q.scaling_matrix_present = true;
        q.scaling_list_present = {1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1};
        q.scaling_list_deltas = {std::vector<int>(16, 2), std::vector<int>(64, -2)};
        q.vui = true;
        q.signal_type = true;
        q.colour_desc = true;
        q.timing = true;
        seeds.push_back({"seed_444_scaling", build(q)});
    }
    for (auto &s : seeds) addMutations(s.first, s.second, rng, 40);
    // 真实编码器（libx264）生成的 SPS（含防竞争字节、真实 VUI 时序），整体解析并做截断与比特翻转。
    const std::vector<std::pair<std::string, std::string>> real = {
    {"100x50", "6742c00ada1c9e788c0440000003004000000c83c489a8"},
    {"1280x720", "6742c01fda014016ec0440000003004000000c83c60ca8"},
    {"176x144", "6742c00bda0b13b011000003000100000300320f142aa0"},
    {"1920x1080", "6742c028da01e0089f97011000000300100000030320f1832a"},
    {"320x240", "6742c00dda0507ec0440000003004000000c83c50aa8"},
    {"640x360", "6742c01eda0280bfe5c044000003000400000300c83c58ba80"},
    {"interlaced", "674d4015f40a087e5c0440000003004000000c87c50aa8"},
    {"yuv420p10le", "676e000da6cb40a0fd80880000030008000003019078a155"},
    {"yuv422p", "677a000dbcb40a0fd808800000030080000019078a1550"},
    {"yuv444p", "67f4000d91968141fb011000000300100000030320f142aa"},
    };
    for (auto &r : real) {
        std::string raw;
        for (size_t i = 0; i + 1 < r.second.size(); i += 2) raw.push_back(static_cast<char>(std::stoi(r.second.substr(i, 2), nullptr, 16)));
        add("real_" + r.first, raw);
        addMutations("real_" + r.first, raw, rng, 20);
    }
    // 随机字节：NAL 头固定为 0x67。
    for (int i = 0; i < 80; ++i) {
        size_t len = 4 + rng.next() % 60;
        std::string s(1, 0x67);
        for (size_t j = 1; j < len; ++j) s.push_back(static_cast<char>(rng.next() >> 56));
        add("random", s);
    }
    Json::Value root;
    root["probe"] = "media/avc";
    root["upstream"] = "ZLMediaKit/ext-codec/H264.cpp getAVCInfo";
    root["cases"] = cases;
    std::cout << root.toStyledString();
    return 0;
}
