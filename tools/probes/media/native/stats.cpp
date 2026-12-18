/*
 * ZLM-53 轨道统计探针：用上游 FrameDispatcher 的 doStatistics 与 Stamp 算 frames、key_frames、gop_size、duration。
 * gop_interval_ms 取决于真实时钟，不进金样。
 *
 * input：{"frames": [{"codec": CodecId 整数, "dts", "pts", "key", "config", "drop"}...]}
 * expect：{"steps": [{"frames", "key_frames", "gop_size", "duration"}...]}（每输入一帧后记一条）
 */

#include <Util/logger.h>
#include <json/json.h>

#include <iostream>
#include <string>
#include <vector>

#include "Extension/Frame.h"

using namespace mediakit;

namespace {

// 丢弃全部日志的通道，避免上游日志混进标准输出的 JSON。
class NullChannel : public toolkit::LogChannel {
public:
    NullChannel() : toolkit::LogChannel("null") {}
    void write(const toolkit::Logger &, const toolkit::LogContextPtr &) override {}
};

// 可以任意指定 key/config/drop 的测试帧，其余行为沿用 FrameImp。
class TestFrame : public FrameImp {
public:
    bool keyFrame() const override { return _key; }
    bool configFrame() const override { return _config; }
    bool dropAble() const override { return _drop; }
    bool _key = false;
    bool _config = false;
    bool _drop = false;
};

struct Spec {
    int codec;
    int64_t dts;
    int64_t pts;
    bool key;
    bool config;
    bool drop;
};

// 登记一个场景：逐帧喂给 FrameDispatcher，并记录每一帧之后的统计值。
void addScenario(Json::Value &cases, const std::string &name, const std::vector<Spec> &specs) {
    FrameDispatcher dispatcher;
    Json::Value c;
    c["name"] = name;
    Json::Value frames(Json::arrayValue);
    Json::Value steps(Json::arrayValue);
    for (const auto &s : specs) {
        Json::Value f;
        f["codec"] = s.codec;
        f["dts"] = static_cast<Json::Int64>(s.dts);
        f["pts"] = static_cast<Json::Int64>(s.pts);
        f["key"] = s.key;
        f["config"] = s.config;
        f["drop"] = s.drop;
        frames.append(f);

        auto frame = FrameImp::create<TestFrame>();
        frame->_codec_id = static_cast<CodecId>(s.codec);
        frame->_dts = static_cast<uint64_t>(s.dts);
        frame->_pts = static_cast<uint64_t>(s.pts);
        frame->_buffer.assign("x", 1);
        frame->_key = s.key;
        frame->_config = s.config;
        frame->_drop = s.drop;
        dispatcher.inputFrame(frame);

        Json::Value st;
        st["frames"] = static_cast<Json::UInt64>(dispatcher.getFrames());
        st["key_frames"] = static_cast<Json::UInt64>(dispatcher.getVideoKeyFrames());
        st["gop_size"] = static_cast<Json::UInt64>(dispatcher.getVideoGopSize());
        st["duration"] = static_cast<Json::Int64>(dispatcher.getDuration());
        steps.append(st);
    }
    c["input"]["frames"] = frames;
    c["expect"]["steps"] = steps;
    cases.append(c);
}

}  // namespace

int main() {
    toolkit::Logger::Instance().add(std::make_shared<NullChannel>());
    const int H264 = 0, AAC = 2;
    Json::Value cases(Json::arrayValue);

    std::vector<Spec> v;
    for (int i = 0; i < 30; ++i) v.push_back({H264, 1000 + i * 40, 1000 + i * 40, i % 10 == 0, false, false});
    addScenario(cases, "video_gop10", v);

    v.clear();
    for (int i = 0; i < 30; ++i) v.push_back({AAC, 5000 + i * 23, 5000 + i * 23, false, false, false});
    addScenario(cases, "audio_only", v);

    v.clear();
    for (int i = 0; i < 12; ++i) v.push_back({H264, i * 40, 0, i == 0 || i == 6, false, false});
    addScenario(cases, "dts_from_zero_pts_zero", v);

    v.clear();
    v.push_back({H264, 1000, 1000, true, false, false});
    v.push_back({H264, 1000, 1000, false, true, false});
    v.push_back({H264, 1040, 1040, false, false, true});
    v.push_back({H264, 1080, 1080, false, false, false});
    v.push_back({H264, 1120, 1120, true, false, false});
    addScenario(cases, "config_and_drop_skipped", v);

    v.clear();
    for (int i = 0; i < 6; ++i) v.push_back({H264, 2000 + i * 40, 2000 + i * 40, i == 0, false, false});
    v.push_back({H264, 9000, 9000, false, false, false});
    v.push_back({H264, 9040, 9040, true, false, false});
    v.push_back({H264, 9080, 9080, false, false, false});
    addScenario(cases, "forward_jump_over_max_delta", v);

    v.clear();
    for (int i = 0; i < 6; ++i) v.push_back({H264, 2000 + i * 40, 2000 + i * 40, i == 0, false, false});
    v.push_back({H264, 1000, 1000, false, false, false});
    v.push_back({H264, 1040, 1040, true, false, false});
    v.push_back({H264, 1080, 1080, false, false, false});
    addScenario(cases, "backward_jump", v);

    v.clear();
    for (int i = 0; i < 6; ++i) v.push_back({H264, 2000 + i * 40, 2000 + i * 40, i == 0, false, false});
    v.push_back({H264, 1990, 1990, false, false, false});
    v.push_back({H264, 2250, 2250, false, false, false});
    v.push_back({H264, 2251, 2251, false, false, false});
    addScenario(cases, "small_backward_and_repeat", v);

    v.clear();
    for (int i = 0; i < 8; ++i) v.push_back({H264, 100 + i * 40, 100 + i * 40 + (i % 2 ? 2000 : 80), i == 0, false, false});
    addScenario(cases, "big_cts", v);

    v.clear();
    for (int i = 0; i < 8; ++i) v.push_back({H264, 100 + i * 40, 100 + i * 40 + (i % 2 ? 80 : 0), i % 4 == 0, false, false});
    addScenario(cases, "b_frames_cts", v);

    v.clear();
    v.push_back({AAC, 0, 0, false, false, false});
    v.push_back({AAC, 23, 23, true, false, false});
    v.push_back({AAC, 46, 46, true, false, false});
    addScenario(cases, "audio_key_flag_ignored", v);

    v.clear();
    addScenario(cases, "no_frames", v);

    Json::Value root;
    root["probe"] = "media/stats";
    root["upstream"] = "ZLMediaKit/src/Extension/Frame.h FrameDispatcher::doStatistics, ZLMediaKit/src/Common/Stamp.cpp";
    root["cases"] = cases;
    std::cout << root.toStyledString();
    return 0;
}
