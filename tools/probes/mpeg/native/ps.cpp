/*
 * ZLM-38 MPEG-PS 探针：链接上游 media-server/libmpeg（编译宏与官方一致：MPEG_H26X_VERIFY、
 * MPEG_ZERO_PAYLOAD_LENGTH、MPEG_DAHUA_AAC_FROM_G711），分别驱动 ps_demuxer 与 ps_muxer。
 *
 * 每个用例在子进程里运行：上游畸形输入下可能崩溃，子进程崩溃时记 crashed=true，Go 版回放时跳过。
 * 上游 assert 经 ZLToolKit 变成 AssertFailedException，官方 PSDecoder 捕获后丢弃这一块数据；
 * 探针同样捕获，返回值记为 -999（复用时 add_stream、input 的返回值也用 -999 表示断言失败）。
 *
 * op=demux
 *   input：  stream_hex 整个输入流；chunk 每次喂多少字节（0 表示一次喂完）
 *   expect： rets 每次 ps_demuxer_input 的返回值；events 按发生顺序的回调：
 *            {"kind":"stream","stream","codecid","finish"} 或
 *            {"kind":"packet","stream","codecid","flags","pts","dts","size","fnv","head_hex"}
 *            （fnv 是整段数据的 FNV-1a 64 位十六进制，head_hex 是前 32 字节）
 * op=mux
 *   input：  codecs 依次加入的流编码；frames 每帧 {index,flags,pts,dts,data_hex 或 data_len+fill}
 *   expect： sids 每次 ps_muxer_add_stream 的返回值；frames 每帧 {ret,out_len,fnv,head_hex,out_hex}
 *            （out_hex 只在输出不超过 4096 字节时给出）
 */

#include <json/json.h>
#include <sys/wait.h>
#include <unistd.h>

#include <cstdint>
#include <cstdio>
#include <cstring>
#include <exception>
#include <iostream>
#include <string>
#include <vector>

extern "C" {
#include "mpeg-proto.h"
#include "mpeg-ps.h"
#include "mpeg-util.h"
}

namespace {

typedef std::string Bytes;

// hexOf 把字节串转成小写十六进制。
std::string hexOf(const void *p, size_t n) {
    static const char *d = "0123456789abcdef";
    std::string s;
    const uint8_t *b = (const uint8_t *)p;
    for (size_t i = 0; i < n; ++i) {
        s.push_back(d[b[i] >> 4]);
        s.push_back(d[b[i] & 15]);
    }
    return s;
}

// unhex 把十六进制还原成字节串。
Bytes unhex(const std::string &h) {
    Bytes out;
    for (size_t i = 0; i + 1 < h.size(); i += 2) out.push_back((char)std::stoi(h.substr(i, 2), nullptr, 16));
    return out;
}

// fnvOf 计算 FNV-1a 64 位。
std::string fnvOf(const void *p, size_t n) {
    uint64_t h = 1469598103934665603ULL;
    const uint8_t *b = (const uint8_t *)p;
    for (size_t i = 0; i < n; ++i) {
        h ^= b[i];
        h *= 1099511628211ULL;
    }
    char buf[20];
    snprintf(buf, sizeof(buf), "%016llx", (unsigned long long)h);
    return buf;
}

// ---------------------------------------------------------------- 合成 PS 流的构造器

// u16 追加大端 16 位。
void u16(Bytes &b, unsigned v) {
    b.push_back((char)((v >> 8) & 0xFF));
    b.push_back((char)(v & 0xFF));
}

// packHeader 构造 MPEG-2（mpeg2=true，14 字节加填充）或 MPEG-1（12 字节）的 pack header。
Bytes packHeader(bool mpeg2, int64_t scr, int stuffing = 0) {
    Bytes b("\x00\x00\x01\xBA", 4);
    const uint32_t rate = 6106;
    if (mpeg2) {
        b.push_back((char)(0x44 | (((scr >> 30) & 7) << 3) | ((scr >> 28) & 3)));
        b.push_back((char)((scr >> 20) & 0xFF));
        b.push_back((char)(0x04 | (((scr >> 15) & 0x1F) << 3) | ((scr >> 13) & 3)));
        b.push_back((char)((scr >> 5) & 0xFF));
        b.push_back((char)(0x04 | ((scr & 0x1F) << 3)));
        b.push_back((char)0x01);
        b.push_back((char)(rate >> 14));
        b.push_back((char)(rate >> 6));
        b.push_back((char)(0x03 | ((rate & 0x3F) << 2)));
        b.push_back((char)(0xF8 | (stuffing & 7)));
        for (int i = 0; i < (stuffing & 7); ++i) b.push_back((char)0xFF);
    } else {
        b.push_back((char)(0x21 | (((scr >> 30) & 7) << 1)));
        b.push_back((char)((scr >> 22) & 0xFF));
        b.push_back((char)((((scr >> 15) & 0x7F) << 1) | 1));
        b.push_back((char)((scr >> 7) & 0xFF));
        b.push_back((char)(((scr & 0x7F) << 1) | 1));
        b.push_back((char)(0x80 | ((rate >> 15) & 0x7F)));
        b.push_back((char)((rate >> 7) & 0xFF));
        b.push_back((char)(((rate & 0x7F) << 1) | 1));
    }
    return b;
}

// systemHeader 构造带一路视频和一路音频的系统头。
Bytes systemHeader() {
    Bytes b("\x00\x00\x01\xBB", 4);
    Bytes body;
    uint32_t rb = 26234;
    body.push_back((char)(0x80 | ((rb >> 15) & 0x7F)));
    body.push_back((char)((rb >> 7) & 0xFF));
    body.push_back((char)(0x01 | ((rb & 0x7F) << 1)));
    body.push_back((char)(1 << 2));
    body.push_back((char)(0x20 | 1));
    body.push_back((char)0x7F);
    body.push_back((char)0xE0);
    body.push_back((char)(0xC0 | 0x20 | (400 >> 8)));
    body.push_back((char)(400 & 0xFF));
    body.push_back((char)0xC0);
    body.push_back((char)(0xC0 | 0));
    body.push_back((char)32);
    u16(b, body.size());
    return b + body;
}

struct Es {
    int codec;
    int sid;
};

// psm 构造节目流映射；ver 是版本号，badLen 不为 0 时把长度字段加上该偏移。
Bytes psm(const std::vector<Es> &es, int ver = 1, int badLen = 0) {
    Bytes b("\x00\x00\x01\xBC", 4);
    Bytes body;
    body.push_back((char)(0xC0 | (ver & 0x1F)));
    body.push_back((char)0x01);
    u16(body, 0);
    Bytes map;
    for (auto &e : es) {
        map.push_back((char)e.codec);
        map.push_back((char)e.sid);
        u16(map, 0);
    }
    u16(body, map.size());
    body += map;
    u16(b, body.size() + 4 + badLen);
    Bytes all = b + body;
    uint32_t crc = mpeg_crc32(0xffffffff, (const uint8_t *)all.data(), (uint32_t)all.size());
    all.push_back((char)(crc & 0xFF));
    all.push_back((char)((crc >> 8) & 0xFF));
    all.push_back((char)((crc >> 16) & 0xFF));
    all.push_back((char)((crc >> 24) & 0xFF));
    return all;
}

// ts5 写 5 字节 PES 时间戳，prefix 是高 4 位标记（0x20 仅 PTS、0x30 PTS+DTS 的 PTS、0x10 DTS）。
void ts5(Bytes &b, int prefix, int64_t t) {
    b.push_back((char)(prefix | (((t >> 30) & 7) << 1) | 1));
    b.push_back((char)((t >> 22) & 0xFF));
    b.push_back((char)((((t >> 15) & 0x7F) << 1) | 1));
    b.push_back((char)((t >> 7) & 0xFF));
    b.push_back((char)(((t & 0x7F) << 1) | 1));
}

// pes 构造 MPEG-2 的 PES；dts<0 表示只有 PTS；lenOverride>=0 时覆盖 PES_packet_length。
Bytes pes(int sid, int64_t pts, int64_t dts, const Bytes &payload, bool align = false, int lenOverride = -1) {
    Bytes b("\x00\x00\x01", 3);
    b.push_back((char)sid);
    Bytes hdr;
    int hl = (dts >= 0 && dts != pts) ? 10 : 5;
    hdr.push_back((char)(0x80 | (align ? 4 : 0)));
    hdr.push_back((char)(hl == 10 ? 0xC0 : 0x80));
    hdr.push_back((char)hl);
    if (hl == 10) {
        ts5(hdr, 0x30, pts);
        ts5(hdr, 0x10, dts);
    } else {
        ts5(hdr, 0x20, pts);
    }
    u16(b, lenOverride >= 0 ? lenOverride : hdr.size() + payload.size());
    return b + hdr + payload;
}

// pes1 构造 MPEG-1 的 PES（只带 PTS）。
Bytes pes1(int sid, int64_t pts, const Bytes &payload, bool withTs = true) {
    Bytes b("\x00\x00\x01", 3);
    b.push_back((char)sid);
    Bytes hdr;
    hdr.push_back((char)0xFF);
    if (withTs) ts5(hdr, 0x20, pts);
    else hdr.push_back((char)0x0F);
    u16(b, hdr.size() + payload.size());
    return b + hdr + payload;
}

// filler 生成不含 00 00 01 的确定性填充字节。
Bytes filler(size_t n, int seed) {
    Bytes b;
    for (size_t i = 0; i < n; ++i) b.push_back((char)(0x11 + ((i * 7 + seed) % 200)));
    return b;
}

// nal 构造一个带 4 字节起始码的 NAL。
Bytes nal(const Bytes &head, size_t n, int seed) {
    return Bytes("\x00\x00\x00\x01", 4) + head + filler(n, seed);
}

// h264Idr 是 SPS+PPS+IDR 一个接入单元。
Bytes h264Idr(size_t n = 40, int seed = 1) {
    return nal(Bytes("\x67\x42\x00\x1e", 4), 6, seed) + nal(Bytes("\x68\xce\x3c\x80", 4), 2, seed) +
           nal(Bytes("\x65\x88\x84\x00", 4), n, seed);
}

// h264P 是一个 P 帧。
Bytes h264P(size_t n = 30, int seed = 2) { return nal(Bytes("\x41\x9a\x24\x6c", 4), n, seed); }

// h264Aud 是 H.264 的 AUD。
Bytes h264Aud() { return Bytes("\x00\x00\x00\x01\x09\xf0", 6); }

// h265Idr 是 VPS+SPS+PPS+IDR 一个接入单元。
Bytes h265Idr(size_t n = 40, int seed = 3) {
    return nal(Bytes("\x40\x01\x0c\x01", 4), 6, seed) + nal(Bytes("\x42\x01\x01\x01", 4), 6, seed) +
           nal(Bytes("\x44\x01\xc0\xf1", 4), 3, seed) + nal(Bytes("\x26\x01\xaf\x08", 4), n, seed);
}

// h265P 是 H.265 的 P 帧。
Bytes h265P(size_t n = 30, int seed = 4) { return nal(Bytes("\x02\x01\xd0\x10", 4), n, seed); }

// adts 构造一个 ADTS 帧（44.1kHz 双声道 LC），总长 7+n。
Bytes adts(size_t n, int seed = 5) {
    size_t len = 7 + n;
    Bytes b;
    b.push_back((char)0xFF);
    b.push_back((char)0xF1);
    b.push_back((char)0x50);
    b.push_back((char)(0x80 | ((len >> 11) & 3)));
    b.push_back((char)((len >> 3) & 0xFF));
    b.push_back((char)(((len & 7) << 5) | 0x1F));
    b.push_back((char)0xFC);
    return b + filler(n, seed);
}

Bytes cat(std::initializer_list<Bytes> l) {
    Bytes b;
    for (auto &x : l) b += x;
    return b;
}

// ---------------------------------------------------------------- 解复用

struct DemuxCtx {
    Json::Value events{Json::arrayValue};
};

// onPacket 记录一个输出包。
int onPacket(void *param, int stream, int codecid, int flags, int64_t pts, int64_t dts, const void *data, size_t bytes) {
    DemuxCtx *c = (DemuxCtx *)param;
    Json::Value e;
    e["kind"] = "packet";
    e["stream"] = stream;
    e["codecid"] = codecid;
    e["flags"] = flags;
    e["pts"] = (Json::Int64)pts;
    e["dts"] = (Json::Int64)dts;
    e["size"] = (Json::UInt64)bytes;
    e["fnv"] = fnvOf(data, bytes);
    e["head_hex"] = hexOf(data, bytes < 32 ? bytes : 32);
    c->events.append(e);
    return 0;
}

// onStream 记录一次 PSM 通知。
void onStream(void *param, int stream, int codecid, const void *extra, int bytes, int finish) {
    DemuxCtx *c = (DemuxCtx *)param;
    Json::Value e;
    e["kind"] = "stream";
    e["stream"] = stream;
    e["codecid"] = codecid;
    e["finish"] = finish;
    c->events.append(e);
}

// runDemux 在当前进程里解复用并把结果写进 out。
void runDemux(const Bytes &stream, size_t chunk, Json::Value &out) {
    DemuxCtx ctx;
    ps_demuxer_t *d = ps_demuxer_create(onPacket, &ctx);
    ps_demuxer_notify_t n = {onStream};
    ps_demuxer_set_notify(d, &n, &ctx);
    Json::Value rets(Json::arrayValue);
    size_t step = chunk == 0 ? stream.size() : chunk;
    if (stream.empty()) step = 1;
    for (size_t i = 0; i < stream.size(); i += step) {
        size_t len = stream.size() - i < step ? stream.size() - i : step;
        // 上游 assert 被 ZLToolKit 改成抛 AssertFailedException，官方 PSDecoder 捕获后丢弃这一块数据；
        // 探针同样捕获并记为 -999，解复用器内部状态保持异常发生时的样子，继续喂后面的块。
        try {
            rets.append(ps_demuxer_input(d, (const uint8_t *)stream.data() + i, len));
        } catch (const std::exception &) {
            rets.append(-999);
        }
    }
    ps_demuxer_destroy(d);
    out["rets"] = rets;
    out["events"] = ctx.events;
}

// ---------------------------------------------------------------- 复用

struct MuxCtx {
    Bytes out;
    Bytes buf;
};

// 复用器的 alloc/free/write 回调：alloc 给一块足够大的缓冲，write 把数据复制到输出。
void *muxAlloc(void *p, size_t bytes) {
    MuxCtx *c = (MuxCtx *)p;
    c->buf.assign(bytes, 0);
    return &c->buf[0];
}
void muxFree(void *p, void *packet) {}
int muxWrite(void *p, int stream, void *packet, size_t bytes) {
    MuxCtx *c = (MuxCtx *)p;
    c->out.append((const char *)packet, bytes);
    return 0;
}

struct Frame {
    int index;
    int flags;
    int64_t pts, dts;
    Bytes data;
    size_t bigLen;
    int fill;
};

// runMux 在当前进程里复用并写出每帧的输出。
void runMux(const std::vector<int> &codecs, const std::vector<Frame> &frames, Json::Value &out) {
    MuxCtx ctx;
    ps_muxer_func_t f = {muxAlloc, muxFree, muxWrite};
    ps_muxer_t *m = ps_muxer_create(&f, &ctx);
    Json::Value sids(Json::arrayValue);
    std::vector<int> ids;
    for (int c : codecs) {
        int r;
        try {
            r = ps_muxer_add_stream(m, c, nullptr, 0);
        } catch (const std::exception &) {
            r = -999;
        }
        sids.append(r);
        ids.push_back(r);
    }
    Json::Value fr(Json::arrayValue);
    for (auto &fm : frames) {
        Bytes data = fm.bigLen ? Bytes(fm.bigLen, (char)fm.fill) : fm.data;
        ctx.out.clear();
        int sid = (fm.index >= 0 && fm.index < (int)ids.size()) ? ids[fm.index] : 0x7F;
        int r;
        try {
            r = ps_muxer_input(m, sid, fm.flags, fm.pts, fm.dts, data.data(), data.size());
        } catch (const std::exception &) {
            r = -999;
        }
        Json::Value e;
        e["ret"] = r;
        e["out_len"] = (Json::UInt64)ctx.out.size();
        e["fnv"] = fnvOf(ctx.out.data(), ctx.out.size());
        e["head_hex"] = hexOf(ctx.out.data(), ctx.out.size() < 256 ? ctx.out.size() : 256);
        if (ctx.out.size() <= 4096) e["out_hex"] = hexOf(ctx.out.data(), ctx.out.size());
        fr.append(e);
    }
    ps_muxer_destroy(m);
    out["sids"] = sids;
    out["frames"] = fr;
}

// ---------------------------------------------------------------- 子进程隔离

// isolated 在子进程里执行 fn，把结果 JSON 通过管道传回；子进程异常退出时返回 crashed=true。
template <typename F>
Json::Value isolated(F fn) {
    int fd[2];
    if (pipe(fd) != 0) return Json::Value();
    fflush(stdout);
    pid_t pid = fork();
    if (pid == 0) {
        close(fd[0]);
        Json::Value out;
        fn(out);
        Json::FastWriter w;
        std::string s = w.write(out);
        size_t off = 0;
        while (off < s.size()) {
            ssize_t n = write(fd[1], s.data() + off, s.size() - off);
            if (n <= 0) break;
            off += n;
        }
        close(fd[1]);
        _exit(0);
    }
    close(fd[1]);
    std::string s;
    char buf[65536];
    ssize_t n;
    while ((n = read(fd[0], buf, sizeof(buf))) > 0) s.append(buf, n);
    close(fd[0]);
    int st = 0;
    waitpid(pid, &st, 0);
    Json::Value v;
    Json::Reader rd;
    if (!WIFEXITED(st) || WEXITSTATUS(st) != 0 || !rd.parse(s, v)) {
        Json::Value c;
        c["crashed"] = true;
        return c;
    }
    return v;
}

Json::Value cases(Json::arrayValue);

// addDemux 追加一条解复用用例。
void addDemux(const std::string &name, const Bytes &stream, size_t chunk) {
    Json::Value c;
    c["name"] = name;
    c["op"] = "demux";
    c["input"]["stream_hex"] = hexOf(stream.data(), stream.size());
    c["input"]["chunk"] = (Json::UInt64)chunk;
    Json::Value out = isolated([&](Json::Value &o) { runDemux(stream, chunk, o); });
    if (out.isMember("crashed")) c["crashed"] = true;
    else c["expect"] = out;
    cases.append(c);
}

// addDemuxChunks 对同一条流用多种切块方式各追加一条用例。
void addDemuxChunks(const std::string &name, const Bytes &stream) {
    const size_t chunks[] = {0, 1, 13, 188};
    for (size_t ch : chunks) addDemux(name + "_c" + std::to_string(ch), stream, ch);
}

// addMux 追加一条复用用例。
void addMux(const std::string &name, const std::vector<int> &codecs, const std::vector<Frame> &frames) {
    Json::Value c;
    c["name"] = name;
    c["op"] = "mux";
    Json::Value cs(Json::arrayValue);
    for (int x : codecs) cs.append(x);
    c["input"]["codecs"] = cs;
    Json::Value fr(Json::arrayValue);
    for (auto &f : frames) {
        Json::Value e;
        e["index"] = f.index;
        e["flags"] = f.flags;
        e["pts"] = (Json::Int64)f.pts;
        e["dts"] = (Json::Int64)f.dts;
        if (f.bigLen) {
            e["data_len"] = (Json::UInt64)f.bigLen;
            e["fill"] = f.fill;
        } else {
            e["data_hex"] = hexOf(f.data.data(), f.data.size());
        }
        fr.append(e);
    }
    c["input"]["frames"] = fr;
    Json::Value out = isolated([&](Json::Value &o) { runMux(codecs, frames, o); });
    if (out.isMember("crashed")) c["crashed"] = true;
    else c["expect"] = out;
    cases.append(c);
}

// lcg 是确定性伪随机数，保证每次录制结果一致。
uint32_t lcg(uint32_t &s) {
    s = s * 1664525u + 1013904223u;
    return s >> 8;
}

// buildDemuxCases 生成全部解复用用例。
void buildDemuxCases() {
    const std::vector<Es> avc = {{PSI_STREAM_H264, 0xE0}, {PSI_STREAM_AAC, 0xC0}};
    Bytes ph = packHeader(true, 90000);
    Bytes sys = systemHeader();
    Bytes m264 = psm(avc);
    Bytes frame1 = cat({ph, sys, m264, pes(0xE0, 90000, 86400, h264Aud() + h264Idr(), true), pes(0xC0, 90000, -1, adts(50))});
    Bytes frame2 = cat({packHeader(true, 93600), pes(0xE0, 93600, -1, h264Aud() + h264P()), pes(0xC0, 93600, -1, adts(60))});
    Bytes frame3 = cat({packHeader(true, 97200), pes(0xE0, 97200, -1, h264Aud() + h264P(35, 9)), pes(0xC0, 97200, -1, adts(40, 8))});
    Bytes basic = frame1 + frame2 + frame3 + packHeader(true, 100800);
    addDemuxChunks("h264_aac", basic);

    // 没有 AUD 的 H.264：靠首片标志切帧。
    Bytes noAud = cat({ph, m264, pes(0xE0, 90000, 86400, h264Idr(), true), packHeader(true, 93600),
                       pes(0xE0, 93600, -1, h264P()), packHeader(true, 97200), pes(0xE0, 97200, -1, h264P(20, 6)),
                       packHeader(true, 100800)});
    addDemuxChunks("h264_noAud", noAud);

    // 一帧分成多个 PES（同 dts）。
    Bytes big = h264Idr(300, 11);
    Bytes multi = cat({ph, m264, pes(0xE0, 90000, 86400, big.substr(0, 150), true), pes(0xE0, 90000, 86400, big.substr(150)),
                       packHeader(true, 93600), pes(0xE0, 93600, -1, h264P()), packHeader(true, 97200)});
    addDemuxChunks("h264_multiPes", multi);

    // H.265。
    Bytes m265 = psm({{PSI_STREAM_H265, 0xE0}});
    Bytes h265 = cat({ph, m265, pes(0xE0, 90000, 86400, h265Idr(), true), packHeader(true, 93600),
                      pes(0xE0, 93600, -1, h265P()), packHeader(true, 97200), pes(0xE0, 97200, -1, h265P(20, 5)),
                      packHeader(true, 100800)});
    addDemuxChunks("h265", h265);

    // 纯音频：AAC 与 G711A，音频靠 dts 变化切包。
    Bytes mA = psm({{PSI_STREAM_AAC, 0xC0}});
    addDemuxChunks("audio_aac", cat({ph, mA, pes(0xC0, 90000, -1, adts(80)), packHeader(true, 93600),
                                      pes(0xC0, 93600, -1, adts(90, 2)), packHeader(true, 97200),
                                      pes(0xC0, 97200, -1, adts(30, 3)), packHeader(true, 100800)}));
    Bytes mG = psm({{PSI_STREAM_AUDIO_G711A, 0xC0}});
    addDemuxChunks("audio_g711", cat({ph, mG, pes(0xC0, 90000, -1, filler(160, 1)), packHeader(true, 93600),
                                       pes(0xC0, 93600, -1, filler(160, 2)), packHeader(true, 97200)}));
    // 两个 PES 同 dts 的音频（合并成一个包）。
    addDemux("audio_sameDts", cat({ph, mG, pes(0xC0, 90000, -1, filler(80, 1)), pes(0xC0, 90000, -1, filler(80, 2)),
                                   packHeader(true, 93600), pes(0xC0, 93600, -1, filler(80, 3)), packHeader(true, 97200)}), 0);

    // MPEG-1 的 pack header 与 PES。
    Bytes m1 = cat({packHeader(false, 90000), pes1(0xE0, 90000, h264Idr()), packHeader(false, 93600),
                    pes1(0xE0, 93600, h264P()), packHeader(false, 97200)});
    addDemuxChunks("mpeg1_noPsm", m1);
    addDemuxChunks("mpeg1_psm", cat({packHeader(false, 90000), m264, pes1(0xE0, 90000, h264Idr()), packHeader(false, 93600),
                                      pes1(0xE0, 93600, h264P()), packHeader(false, 97200)}));
    addDemux("mpeg1_noTimestamp", cat({packHeader(false, 90000), m264, pes1(0xE0, 90000, h264Idr(), false),
                                       packHeader(false, 93600)}), 0);

    // 宏 MPEG_H26X_VERIFY：PSM 缺失，视频流 E0 靠内容推断编码。
    addDemuxChunks("verify_h264", cat({ph, pes(0xE0, 90000, 86400, h264Idr(), true), packHeader(true, 93600),
                                        pes(0xE0, 93600, -1, h264P()), packHeader(true, 97200), pes(0xE0, 97200, -1, h264P()),
                                        packHeader(true, 100800)}));
    addDemuxChunks("verify_h265", cat({ph, pes(0xE0, 90000, 86400, h265Idr(), true), packHeader(true, 93600),
                                        pes(0xE0, 93600, -1, h265P()), packHeader(true, 97200), pes(0xE0, 97200, -1, h265P()),
                                        packHeader(true, 100800)}));
    addDemux("verify_onlyP", cat({ph, pes(0xE0, 90000, -1, h264P()), packHeader(true, 93600), pes(0xE0, 93600, -1, h264P()),
                                  packHeader(true, 97200)}), 0);
    addDemux("verify_audioNoPsm", cat({ph, pes(0xC0, 90000, -1, adts(50)), packHeader(true, 93600)}), 0);
    // PSM 里把视频标成 0（保留类型）也会触发推断。
    addDemux("verify_psmReserved", cat({ph, psm({{PSI_STREAM_RESERVED, 0xE0}}), pes(0xE0, 90000, 86400, h264Idr(), true),
                                        packHeader(true, 93600), pes(0xE0, 93600, -1, h264P()), packHeader(true, 97200)}), 0);

    // 宏 MPEG_ZERO_PAYLOAD_LENGTH：海康视频 PES 长度为 0，靠下一个起始码定长。
    Bytes hik = cat({ph, m264, pes(0xE0, 90000, 86400, h264Aud() + h264Idr(), true, 0), packHeader(true, 93600),
                     pes(0xE0, 93600, -1, h264Aud() + h264P(), false, 0), packHeader(true, 97200),
                     pes(0xE0, 97200, -1, h264Aud() + h264P(20, 3), false, 0), packHeader(true, 100800)});
    addDemuxChunks("hik_zeroLength", hik);
    // 找不到下一个 PES 起始码时先暂存，等下一块数据。
    addDemuxChunks("hik_zeroLengthNoNext", cat({ph, m264, pes(0xE0, 90000, 86400, h264Aud() + h264Idr(), true, 0)}));
    // 长度为 0 的音频 PES 不适用该宏。
    addDemux("hik_zeroLengthAudio", cat({ph, mA, pes(0xC0, 90000, -1, adts(50), false, 0), packHeader(true, 93600)}), 0);

    // 宏 MPEG_DAHUA_AAC_FROM_G711：PSM 标 G711A，载荷其实是 ADTS。
    Bytes dahua = cat({ph, mG, pes(0xC0, 90000, -1, adts(50)), packHeader(true, 93600), pes(0xC0, 93600, -1, adts(60, 2)),
                       packHeader(true, 97200), pes(0xC0, 97200, -1, adts(70, 3) + adts(20, 4)), packHeader(true, 100800)});
    addDemuxChunks("dahua_aac", dahua);
    // 一包里两个 ADTS，长度链能闭合。
    // 长度链不闭合（尾部多出字节）则保持 G711。
    addDemux("dahua_notClosed", cat({ph, mG, pes(0xC0, 90000, -1, adts(50) + Bytes("\x01\x02\x03", 3)), packHeader(true, 93600),
                                     pes(0xC0, 93600, -1, filler(160, 3)), packHeader(true, 97200)}), 0);
    Bytes mGu = psm({{PSI_STREAM_AUDIO_G711U, 0xC0}});
    addDemux("dahua_g711u", cat({ph, mGu, pes(0xC0, 90000, -1, adts(50)), packHeader(true, 93600), pes(0xC0, 93600, -1, adts(50)),
                                 packHeader(true, 97200)}), 0);
    addDemux("dahua_tooShort", cat({ph, mG, pes(0xC0, 90000, -1, Bytes("\xFF\xF1\x50\x80\x01\x1F\xFC", 7)), packHeader(true, 93600)}), 0);

    // 杂项包：padding、private_stream_2、系统头、PSD、无 PSM 的未知流、节目流结束码。
    Bytes padding = Bytes("\x00\x00\x01\xBE", 4);
    u16(padding, 6);
    padding += filler(6, 1);
    Bytes priv2 = Bytes("\x00\x00\x01\xBF", 4);
    u16(priv2, 8);
    priv2 += filler(8, 2);
    Bytes psd = Bytes("\x00\x00\x01\xFF", 4);
    u16(psd, 20);
    psd += Bytes("\x00\x01", 2) + Bytes(18, '\x01');
    addDemuxChunks("misc_packets", cat({ph, sys, m264, padding, priv2, psd, pes(0xE0, 90000, 86400, h264Idr(), true),
                                         packHeader(true, 93600), pes(0xE0, 93600, -1, h264P()), packHeader(true, 97200),
                                         Bytes("\x00\x00\x01\xB9", 4)}));
    addDemux("misc_unknownSid", cat({ph, m264, pes(0xC1, 90000, -1, adts(50)), pes(0xE0, 90000, 86400, h264Idr(), true),
                                     packHeader(true, 93600), pes(0xE0, 93600, -1, h264P()), packHeader(true, 97200)}), 0);
    addDemux("misc_privateStream1", cat({ph, m264, pes(0xBD, 90000, -1, filler(30, 1)), pes(0xE0, 90000, 86400, h264Idr(), true),
                                         packHeader(true, 93600), pes(0xE0, 93600, -1, h264P()), packHeader(true, 97200)}), 0);
    addDemux("misc_hikPackThenPes", cat({ph, m264, Bytes("\x00\x00\x01\xBA", 4) + Bytes("\x00\x00\x01", 3), pes(0xE0, 90000, 86400, h264Idr(), true),
                                         packHeader(true, 93600), pes(0xE0, 93600, -1, h264P()), packHeader(true, 97200)}), 0);
    addDemux("misc_stuffingPack", cat({packHeader(true, 90000, 5), m264, pes(0xE0, 90000, 86400, h264Idr(), true),
                                       packHeader(true, 93600, 7), pes(0xE0, 93600, -1, h264P()), packHeader(true, 97200, 3)}), 0);

    // PSM：版本变化重发通知；多种异常。
    addDemux("psm_versionChange", cat({ph, psm(avc, 1), pes(0xE0, 90000, 86400, h264Idr(), true), packHeader(true, 93600), psm(avc, 2),
                                       pes(0xE0, 93600, -1, h264P()), packHeader(true, 97200), psm(avc, 2),
                                       pes(0xE0, 97200, -1, h264P()), packHeader(true, 100800)}), 0);
    addDemux("psm_streamAdded", cat({ph, psm({{PSI_STREAM_H264, 0xE0}}, 1), pes(0xE0, 90000, 86400, h264Idr(), true),
                                     packHeader(true, 93600), psm(avc, 1), pes(0xC0, 93600, -1, adts(40)),
                                     packHeader(true, 97200)}), 0);
    std::vector<Es> many;
    for (int i = 0; i < 20; ++i) many.push_back({PSI_STREAM_H264, 0xE0 + (i % 16)});
    for (int i = 0; i < 4; ++i) many.push_back({PSI_STREAM_AAC, 0xC0 + i});
    addDemux("psm_tooManyStreams", cat({ph, psm(many), pes(0xE0, 90000, 86400, h264Idr(), true), packHeader(true, 93600)}), 0);
    addDemux("psm_badLengthShort", cat({ph, psm(avc, 1, -4), pes(0xE0, 90000, 86400, h264Idr(), true), packHeader(true, 93600)}), 0);
    addDemux("psm_badLengthLong", cat({ph, psm(avc, 1, 30), pes(0xE0, 90000, 86400, h264Idr(), true), packHeader(true, 93600)}), 0);
    Bytes psmCut = psm(avc);
    addDemux("psm_truncated", ph + psmCut.substr(0, psmCut.size() - 7), 0);
    addDemux("psm_extension", cat({ph, psm({{PSI_STREAM_H264, 0xE0}, {PSI_STREAM_AAC, 0xFD}}), pes(0xE0, 90000, 86400, h264Idr(), true),
                                   packHeader(true, 93600)}), 0);
    addDemux("psm_zeroLength", cat({ph, Bytes("\x00\x00\x01\xBC\x00\x00", 6), pes(0xE0, 90000, 86400, h264Idr(), true),
                                    packHeader(true, 93600)}), 0);

    // PES 头异常：长度比头短、头长度越界、没有 PTS。
    addDemux("pes_lenTooSmall", cat({ph, m264, pes(0xE0, 90000, 86400, h264Idr(), true, 5), packHeader(true, 93600),
                                     pes(0xE0, 93600, -1, h264P()), packHeader(true, 97200)}), 0);
    addDemux("pes_audioLenWrong", cat({ph, mA, pes(0xC0, 90000, -1, adts(50), false, 20), packHeader(true, 93600),
                                       pes(0xC0, 93600, -1, adts(40)), packHeader(true, 97200)}), 0);
    addDemux("pes_audioLenTooLong", cat({ph, mA, pes(0xC0, 90000, -1, adts(50), false, 400), packHeader(true, 93600),
                                         pes(0xC0, 93600, -1, adts(40)), packHeader(true, 97200)}), 0);

    // 异常流：截断、起始码丢失、开头垃圾、中间垃圾、无 pack header、空输入。
    addDemux("bad_empty", Bytes(), 0);
    addDemux("bad_onlyPack", ph, 0);
    addDemuxChunks("bad_leadingGarbage", Bytes("\x12\x34\x56\x78\x00\x00\x02", 7) + basic);
    addDemux("bad_garbageBetween", cat({frame1, filler(37, 4), frame2, filler(5, 6), frame3}), 0);
    addDemux("bad_noPackHeader", cat({m264, pes(0xE0, 90000, 86400, h264Idr(), true), pes(0xE0, 93600, -1, h264P())}), 0);
    addDemux("bad_truncatedPes", basic.substr(0, basic.size() - 40), 0);
    addDemux("bad_truncatedPackHeader", ph.substr(0, 8), 0);
    addDemux("bad_startCodeLost", cat({ph, m264, pes(0xE0, 90000, 86400, h264Idr(), true), Bytes("\x00\x01\xBA", 3),
                                       Bytes(12, '\x55'), pes(0xE0, 93600, -1, h264P()), packHeader(true, 97200)}), 0);
    addDemux("bad_videoWithPackStartCode", cat({ph, m264, pes(0xE0, 90000, 86400, h264Idr(), true),
                                                packHeader(true, 93600), pes(0xE0, 93600, -1, h264P() + Bytes("\x00\x00\x01\xBA\x44", 5) + filler(20, 3)),
                                                packHeader(true, 97200), pes(0xE0, 97200, -1, h264P())}), 0);

    // 大帧：一帧 9000 字节分两个 PES。
    Bytes bigFrame = h264Idr(9000, 12);
    addDemuxChunks("h264_bigFrame", cat({ph, m264, pes(0xE0, 90000, 86400, bigFrame.substr(0, 6000), true),
                                         pes(0xE0, 90000, 86400, bigFrame.substr(6000)), packHeader(true, 93600),
                                         pes(0xE0, 93600, -1, h264P()), packHeader(true, 97200)}));
}

// buildFuzzCases 对基础流做确定性随机变异，检查“不崩溃、不乱输出”的行为是否一致。
void buildFuzzCases() {
    const std::vector<Es> avc = {{PSI_STREAM_H264, 0xE0}, {PSI_STREAM_AAC, 0xC0}};
    Bytes base = cat({packHeader(true, 90000), systemHeader(), psm(avc), pes(0xE0, 90000, 86400, h264Aud() + h264Idr(20), true),
                      pes(0xC0, 90000, -1, adts(20)), packHeader(true, 93600), pes(0xE0, 93600, -1, h264Aud() + h264P(18)),
                      pes(0xC0, 93600, -1, adts(22, 7)), packHeader(true, 97200), pes(0xE0, 97200, -1, h264Aud() + h264P(16, 5)),
                      packHeader(true, 100800)});
    const size_t chunkChoices[] = {0, 1, 3, 64, 1000};
    uint32_t seed = 20261218;
    for (int i = 0; i < 200; ++i) {
        Bytes s = base;
        int kind = lcg(seed) % 4;
        if (kind == 0) {
            int n = 1 + lcg(seed) % 3;
            for (int k = 0; k < n; ++k) s[lcg(seed) % s.size()] = (char)(lcg(seed) & 0xFF);
        } else if (kind == 1) {
            s.resize(1 + lcg(seed) % s.size());
        } else if (kind == 2) {
            size_t at = lcg(seed) % s.size();
            size_t len = 1 + lcg(seed) % 20;
            s.erase(at, len);
        } else {
            size_t at = lcg(seed) % s.size();
            Bytes junk;
            for (int k = 0; k < 1 + (int)(lcg(seed) % 12); ++k) junk.push_back((char)(lcg(seed) & 0xFF));
            s.insert(at, junk);
        }
        size_t chunk = chunkChoices[lcg(seed) % 5];
        addDemux("fuzz_" + std::to_string(i), s, chunk);
    }
}

// buildMuxCases 生成全部复用用例。
void buildMuxCases() {
    Bytes aac = adts(100);
    auto F = [](int idx, int flags, int64_t pts, int64_t dts, const Bytes &d) {
        Frame f;
        f.index = idx;
        f.flags = flags;
        f.pts = pts;
        f.dts = dts;
        f.data = d;
        f.bigLen = 0;
        f.fill = 0;
        return f;
    };
    std::vector<Frame> v;
    v.push_back(F(0, 1, 90000, 86400, h264Idr()));
    v.push_back(F(1, 0, 90000, 90000, aac));
    v.push_back(F(0, 0, 93600, 93600, h264P()));
    v.push_back(F(1, 0, 93600, 93600, adts(90, 2)));
    addMux("h264_aac", {PSI_STREAM_H264, PSI_STREAM_AAC}, v);

    std::vector<Frame> v2;
    v2.push_back(F(0, 1, 3600, 0, h264Idr()));
    v2.push_back(F(0, 1, 90000, 90000, h264Idr(20, 9)));
    v2.push_back(F(0, 0x8001, 180000, 176400, h264Aud() + h264Idr()));
    v2.push_back(F(0, 0x8000, 183600, 183600, h264Aud() + h264P()));
    v2.push_back(F(0, 0, 0, 0, h264P()));
    addMux("h264_flags", {PSI_STREAM_H264}, v2);

    std::vector<Frame> v3;
    for (int i = 0; i < 65; ++i) v3.push_back(F(0, i == 0 ? 1 : 0, 90000 + i * 3600, 90000 + i * 3600, i == 0 ? h264Idr() : h264P(10 + i % 5, i)));
    v3.push_back(F(0, 1, 90000 + 65 * 3600, 90000 + 65 * 3600, h264Idr()));
    v3.push_back(F(0, 0, 90000 + 66 * 3600, 90000 + 66 * 3600, h264P()));
    addMux("h264_psmPeriod", {PSI_STREAM_H264}, v3);

    std::vector<Frame> v4;
    v4.push_back(F(0, 1, 90000, 86400, h265Idr()));
    v4.push_back(F(0, 0, 93600, 93600, h265P()));
    v4.push_back(F(0, 0x8000, 97200, 97200, Bytes("\x00\x00\x00\x01\x46\x01\x50", 7) + h265P()));
    addMux("h265", {PSI_STREAM_H265}, v4);

    std::vector<Frame> v5;
    v5.push_back(F(0, 0, 90000, 90000, aac));
    v5.push_back(F(0, 0, 93600, 93600, adts(10, 3)));
    addMux("audio_only", {PSI_STREAM_AAC}, v5);
    std::vector<Frame> v5b;
    v5b.push_back(F(0, 0, 90000, 90000, filler(160, 1)));
    addMux("audio_g711", {PSI_STREAM_AUDIO_G711A, PSI_STREAM_AUDIO_G711U}, v5b);

    Frame big;
    big.index = 0;
    big.flags = 1;
    big.pts = 90000;
    big.dts = 86400;
    big.bigLen = 140000;
    big.fill = 0x55;
    std::vector<Frame> v6 = {big};
    addMux("big_frame_split", {PSI_STREAM_H264}, v6);
    Frame big2 = big;
    big2.bigLen = 0xFF80 - 9 - 5 - 10;
    big2.flags = 0;
    addMux("big_frame_boundary", {PSI_STREAM_H264}, {big2});

    addMux("unknown_stream", {PSI_STREAM_H264}, {F(3, 0, 0, 0, h264P()), F(-1, 0, 0, 0, h264P())});
    addMux("unsupported_codec", {PSI_STREAM_H264, 0x06, PSI_STREAM_AUDIO_OPUS, PSI_STREAM_VP8}, {F(0, 1, 90000, 90000, h264Idr())});
    std::vector<int> manyVideo(18, PSI_STREAM_H264);
    addMux("too_many_streams", manyVideo, {F(15, 1, 90000, 90000, h264Idr())});
    addMux("mpeg4_video", {PSI_STREAM_MPEG4, PSI_STREAM_AUDIO_G711A}, {F(0, 1, 90000, 90000, filler(50, 1)), F(1, 0, 90000, 90000, filler(160, 2))});
    addMux("pts_dts_diff", {PSI_STREAM_H264}, {F(0, 1, 0x1FFFFFFFFLL, 0x1FFFFFFFELL, h264Idr()), F(0, 0, 0x100000000LL, 0x100000000LL, h264P())});
}

}  // namespace

int main() {
    Json::Value root;
    root["probe"] = "mpeg/ps";
    root["upstream"] = "media-server/libmpeg/source/mpeg-ps-dec.c, mpeg-ps-enc.c, mpeg-pes.c, mpeg-packet.c, mpeg-psm.c, mpeg-ts-h264.c, mpeg-ts-h265.c";
    buildDemuxCases();
    buildFuzzCases();
    buildMuxCases();
    root["cases"] = cases;
    std::cout << root.toStyledString();
    return 0;
}
