/*
 * ZLM-68 jsoncpp 读入探针：同一份文档分别走遗留 Reader 与 operator>>（CharReader 默认）。
 *
 * === 覆盖对照表 ===
 * Reader::parse / Features::all() → legacy 全部 err_*、num_*、partial_*、depth_*
 * OurReader 尾逗号 → err_trail_comma_*、stream err_extra_non_whitespace
 * operator>> RuntimeError → stream.exception 字段（见 err_trail_comma_array、err_extra_non_ws 等）
 * recoverFromError 保留部分 root → partial_*
 * 未覆盖：Reader(Features::strictMode) 下 strictRoot 文案、CharReaderBuilder 非默认、getStructuredErrors
 *
 * input：doc_hex / nest / doc_repeat（prefix+repeat+suffix 生成大文档，不进金样原文）
 * expect ≥64KB 字符串记 length+sha256_hex
 */

#include <json/json.h>
#include <openssl/sha.h>

#include <cctype>
#include <cstdint>
#include <iostream>
#include <sstream>
#include <string>
#include <vector>

namespace {

constexpr size_t kDigestMinBytes = 65536;


int hexNibble(char c) {
    if (c >= '0' && c <= '9') return c - '0';
    if (c >= 'a' && c <= 'f') return c - 'a' + 10;
    return -1;
}

bool decodeHex(const std::string &hex, std::string *out, std::string *err) {
    if (hex.empty()) { *out = ""; return true; }
    if (hex.size() % 2 != 0) { *err = "hex odd"; return false; }
    out->clear();
    for (size_t i = 0; i < hex.size(); i += 2) {
        int hi = hexNibble(hex[i]);
        int lo = hexNibble(hex[i + 1]);
        if (hi < 0 || lo < 0) { *err = "hex bad"; return false; }
        out->push_back(static_cast<char>((hi << 4) | lo));
    }
    return true;
}

std::string sha256Hex(const std::string &data) {
    unsigned char digest[SHA256_DIGEST_LENGTH];
    SHA256(reinterpret_cast<const unsigned char *>(data.data()), data.size(), digest);
    static const char *kHex = "0123456789abcdef";
    std::string out(SHA256_DIGEST_LENGTH * 2, '0');
    for (unsigned int i = 0; i < SHA256_DIGEST_LENGTH; ++i) {
        out[i * 2] = kHex[digest[i] >> 4];
        out[i * 2 + 1] = kHex[digest[i] & 0x0f];
    }
    return out;
}

void setStringOrDigest(Json::Value *obj, const char *key, const std::string &s) {
    if (s.size() >= kDigestMinBytes) {
        Json::Value dig(Json::objectValue);
        dig["length"] = static_cast<Json::UInt64>(s.size());
        dig["sha256_hex"] = sha256Hex(s);
        (*obj)[key] = dig;
    } else {
        (*obj)[key] = s;
    }
}

void digestLegacyObject(Json::Value *leg) {
    if (leg->isMember("errors") && (*leg)["errors"].isString()) {
        const std::string e = (*leg)["errors"].asString();
        leg->removeMember("errors");
        setStringOrDigest(leg, "errors", e);
    }
    if (leg->isMember("styled") && (*leg)["styled"].isString()) {
        const std::string e = (*leg)["styled"].asString();
        leg->removeMember("styled");
        setStringOrDigest(leg, "styled", e);
    }
}

void digestStreamObject(Json::Value *stream) {
    if (stream->isMember("styled") && (*stream)["styled"].isString()) {
        const std::string e = (*stream)["styled"].asString();
        stream->removeMember("styled");
        setStringOrDigest(stream, "styled", e);
    }
}

bool docFromInput(const Json::Value &input, std::string *doc, std::string *err) {
    if (input.isMember("doc_hex")) return decodeHex(input["doc_hex"].asString(), doc, err);
    if (input.isMember("doc_repeat")) {
        const Json::Value &r = input["doc_repeat"];
        std::string pre, rep, suf;
        if (!decodeHex(r["prefix_hex"].asString(), &pre, err)) return false;
        if (!decodeHex(r["repeat_hex"].asString(), &rep, err)) return false;
        if (!decodeHex(r["suffix_hex"].asString(), &suf, err)) return false;
        const int count = r["count"].asInt();
        doc->clear();
        doc->reserve(pre.size() + suf.size() + rep.size() * static_cast<size_t>(count));
        doc->append(pre);
        for (int i = 0; i < count; ++i) doc->append(rep);
        doc->append(suf);
        return true;
    }
    if (input.isMember("nest")) {
        const Json::Value &n = input["nest"];
        std::string open, close, core;
        if (!decodeHex(n["open_hex"].asString(), &open, err)) return false;
        if (!decodeHex(n["close_hex"].asString(), &close, err)) return false;
        if (!decodeHex(n["core_hex"].asString(), &core, err)) return false;
        const int depth = n["depth"].asInt();
        doc->clear();
        doc->reserve(static_cast<size_t>(depth) * (open.size() + close.size()) + core.size());
        for (int i = 0; i < depth; ++i) doc->append(open);
        doc->append(core);
        for (int i = 0; i < depth; ++i) doc->append(close);
        return true;
    }
    *err = "no doc";
    return false;
}

Json::Value runLegacy(const std::string &doc) {
    Json::Value root;
    Json::Reader reader;
    Json::Value leg;
    try {
        const bool ok = reader.parse(doc, root, true);
        leg["ok"] = ok;
        leg["errors"] = reader.getFormattedErrorMessages();
    } catch (const Json::Exception &ex) {
        leg["ok"] = false;
        leg["errors"] = ex.what();
    }
    leg["styled"] = root.toStyledString();
    return leg;
}

Json::Value runStream(const std::string &doc) {
    Json::Value root;
    Json::Value stream;
    std::istringstream ss(doc);
    try {
        ss >> root;
        stream["styled"] = root.toStyledString();
    } catch (const Json::Exception &ex) {
        stream["exception"] = ex.what();
        stream["styled"] = root.toStyledString();
    }
    return stream;
}

void appendReaderCase(Json::Value *cases, const char *name, const Json::Value &input) {
    std::string doc;
    std::string err;
    if (!docFromInput(input, &doc, &err)) {
        std::cerr << "doc build " << name << ": " << err << "\n";
        std::exit(1);
    }
    Json::Value item;
    item["name"] = name;
    item["input"] = input;
    Json::Value expect;
    Json::Value leg = runLegacy(doc);
    digestLegacyObject(&leg);
    Json::Value stream = runStream(doc);
    digestStreamObject(&stream);
    expect["legacy"] = leg;
    expect["stream"] = stream;
    item["expect"] = expect;
    cases->append(item);
}

void docHexCase(Json::Value *cases, const char *name, const char *hex) {
    Json::Value input;
    input["doc_hex"] = hex;
    appendReaderCase(cases, name, input);
}

void registerReaderCases(Json::Value *cases) {
    docHexCase(cases, "err_syntax_value_expected", "7b227472617a227d");
    docHexCase(cases, "err_missing_colon", "7b226122317d");
    docHexCase(cases, "err_missing_comma_or_brace_object", "7b2261223a31202262223a327d");
    docHexCase(cases, "err_missing_brace_or_member", "7b2261223a31");
    docHexCase(cases, "err_missing_comma_or_bracket_array", "5b3120325d");
    docHexCase(cases, "err_missing_bracket_array", "5b312c32");
    docHexCase(cases, "err_not_a_number", "7b2261223a4e614e7d");
    docHexCase(cases, "err_empty_escape", "225c22");
    docHexCase(cases, "err_bad_escape", "225c7822");
    docHexCase(cases, "err_unicode_hex_digit", "225c754730303022");
    docHexCase(cases, "err_unicode_four_digits", "225c75313222");
    docHexCase(cases, "err_surrogate_expect_u", "225c754438303022");
    docHexCase(cases, "err_surrogate_six_more", "225c75443830305c7522");
    docHexCase(cases, "err_extra_non_ws", "7b2261223a317d666f6f");
    docHexCase(cases, "err_object_comma_only", "7b2261223a312c7d");
    docHexCase(cases, "err_array_comma_only", "5b312c5d");
    docHexCase(cases, "err_missing_brace_close", "7b2261223a317d");
    docHexCase(cases, "err_array_extra_bracket", "5b5d5d");
    docHexCase(cases, "err_eof_in_string", "22");
    docHexCase(cases, "err_bad_token_brace", "7b5d");
    docHexCase(cases, "err_lone_low_surrogate", "225c754443303022");
    docHexCase(cases, "lit_true", "74727565");
    docHexCase(cases, "lit_false", "66616c7365");
    docHexCase(cases, "lit_null", "6e756c6c");
    docHexCase(cases, "lit_True", "54727565");
    docHexCase(cases, "lit_NULL", "4e554c4c");
    docHexCase(cases, "lit_tru", "747275");
    docHexCase(cases, "lit_nul", "6e756c");
    docHexCase(cases, "lit_NaN", "4e614e");
    docHexCase(cases, "lit_Infinity", "496e66696e697479");
    docHexCase(cases, "lit_neg_Infinity", "2d496e66696e697479");
    docHexCase(cases, "lit_plus_Infinity", "2b496e66696e697479");
    docHexCase(cases, "lit_null_upper", "4e554c4c20");
    docHexCase(cases, "num_zero", "30");
    docHexCase(cases, "num_neg_zero", "2d30");
    docHexCase(cases, "num_one", "31");
    docHexCase(cases, "num_neg_one", "2d31");
    docHexCase(cases, "num_leading_zero", "3031");
    docHexCase(cases, "num_plus_one", "2b31");
    docHexCase(cases, "num_one_dot", "312e");
    docHexCase(cases, "num_dot_five", "2e35");
    docHexCase(cases, "num_1e3", "316533");
    docHexCase(cases, "num_1Em3", "31452d33");
    docHexCase(cases, "num_1e_incomplete", "3165");
    docHexCase(cases, "num_1e_plus", "31652b");
    docHexCase(cases, "num_hex_like", "30783130");
    docHexCase(cases, "num_double_minus", "2d2d31");
    docHexCase(cases, "num_i64_max", "39323233333732303336383534373735383037");
    docHexCase(cases, "num_i64_maxp1", "39323233333732303336383534373735383038");
    docHexCase(cases, "num_u64_max", "3138343436373434303733373039353531363135");
    docHexCase(cases, "num_u64_maxp1", "3138343436373434303733373039353531363136");
    docHexCase(cases, "num_neg_i64_min", "2d39323233333732303336383534373735383038");
    docHexCase(cases, "num_neg_i64_min_m1", "2d39323233333732303336383534373735383039");
    docHexCase(cases, "num_long_frac", "312e30303030303030303030303030303030303030303030303030303030303030303030303030303030303030303030303030303030303030303030303031");
    docHexCase(cases, "num_1e400", "3165343030");
    docHexCase(cases, "num_neg_1e400", "2d3165343030");
    docHexCase(cases, "num_real_neg15", "2d312e35");
    docHexCase(cases, "num_real_123", "3132332e343536");
    docHexCase(cases, "str_escape_b", "225c6222");
    docHexCase(cases, "str_escape_f", "225c6622");
    docHexCase(cases, "str_escape_n", "225c6e22");
    docHexCase(cases, "str_escape_r", "225c7222");
    docHexCase(cases, "str_escape_t", "225c7422");
    docHexCase(cases, "str_escape_slash", "225c2f22");
    docHexCase(cases, "str_escape_backslash", "225c5c22");
    docHexCase(cases, "str_escape_quote", "225c2222");
    docHexCase(cases, "str_u0000", "225c753030303022");
    docHexCase(cases, "str_u00e9", "225c753030653922");
    docHexCase(cases, "str_emoji_surrogate", "225c75443833445c754445303022");
    docHexCase(cases, "str_lone_high_surrogate", "225c754438334422");
    docHexCase(cases, "str_lone_low_surrogate", "225c754445303022");
    docHexCase(cases, "str_u12_short", "225c75313222");
    docHexCase(cases, "str_x_illegal", "225c7822");
    docHexCase(cases, "str_raw_nul", "220022");
    docHexCase(cases, "str_raw_tab", "220922");
    docHexCase(cases, "str_raw_lf", "220a22");
    docHexCase(cases, "str_raw_unit_sep", "221f22");
    docHexCase(cases, "str_raw_del", "227f22");
    docHexCase(cases, "str_utf8_cp1252", "22c3bf22");
    docHexCase(cases, "str_empty", "2222");
    {
        Json::Value input;
        input["doc_repeat"]["prefix_hex"] = "22";
        input["doc_repeat"]["repeat_hex"] = "61";
        input["doc_repeat"]["count"] = 65537;
        input["doc_repeat"]["suffix_hex"] = "22";
        appendReaderCase(cases, "str_64k_plus", input);
    }
    docHexCase(cases, "cmt_line_before_root", "2f2f630a31");
    docHexCase(cases, "cmt_line_after_root", "312f2f63");
    docHexCase(cases, "cmt_block_wrap_root", "2f2a632a2f31");
    docHexCase(cases, "cmt_between_array_elems", "5b312c2f2a632a2f325d");
    docHexCase(cases, "cmt_between_object_kv", "7b2261223a312c2f2a632a2f2262223a327d");
    docHexCase(cases, "cmt_before_colon", "7b2261222f2a632a2f3a317d");
    docHexCase(cases, "cmt_after_colon", "7b2261223a2f2a632a2f317d");
    docHexCase(cases, "cmt_before_comma_obj", "7b2261223a312f2a632a2f2c2262223a327d");
    docHexCase(cases, "cmt_before_comma_arr", "5b312f2a632a2f2c325d");
    docHexCase(cases, "cmt_unclosed_block", "2f2a6e6f");
    docHexCase(cases, "cmt_nested_block", "2f2a202f2a202a2f202a2f31");
    docHexCase(cases, "cmt_nul_inside", "2f2a002a2f31");
    docHexCase(cases, "cmt_collect_root", "7b0a2f2f20630a2261223a317d");
    docHexCase(cases, "cmt_line_between_pairs", "7b2261223a312c0a2f2f780a2262223a327d");
    docHexCase(cases, "partial_object_comma", "7b2261223a312c");
    docHexCase(cases, "partial_array_elem", "5b312c");
    docHexCase(cases, "partial_deep_nest", "5b5b5b5b5b31");
    docHexCase(cases, "partial_object_key", "7b226122");
    docHexCase(cases, "partial_string", "22556e66");
    docHexCase(cases, "partial_number", "31322e");
    docHexCase(cases, "partial_trail_backslash", "225c");
    docHexCase(cases, "partial_object_after_val", "7b2261223a31");
    docHexCase(cases, "trail_comma_object", "7b2261223a312c7d");
    docHexCase(cases, "trail_comma_array", "5b312c5d");
    docHexCase(cases, "trail_comma_array_strict", "5b312c322c5d");
    docHexCase(cases, "dup_key", "7b2261223a312c2261223a327d");
    docHexCase(cases, "utf8_bom", "efbbbf7b7d");
    docHexCase(cases, "empty_doc", "");
    docHexCase(cases, "whitespace_only", "20090a");
    docHexCase(cases, "extra_after_root", "7b7d2020666f6f");
    docHexCase(cases, "extra_after_scalar", "313120666f6f");
    docHexCase(cases, "object_empty", "7b7d");
    docHexCase(cases, "array_empty", "5b5d");
    docHexCase(cases, "str_embed_nul_escape", "225c7530303022");
    docHexCase(cases, "str_illegal_utf8_lone_cont", "c328");
    docHexCase(cases, "str_utf8_surrogate_ed_a080", "eda080");
    docHexCase(cases, "str_long_escape_u", "225c753030313222");
    docHexCase(cases, "str_mixed_valid", "225c6e5c7422");
    docHexCase(cases, "str_quote_inside", "226162226322");
    docHexCase(cases, "str_backslash_pair", "225c5c225c22");
    docHexCase(cases, "str_raw_ff", "22ff22");
    docHexCase(cases, "str_parse_ascii", "2231323322");
    docHexCase(cases, "str_parse_utf8_cjk", "e4b8ade69687");
    docHexCase(cases, "str_parse_emoji_bytes", "f09f9880");
    docHexCase(cases, "valid_object_two", "7b2261223a312c2262223a327d");
    docHexCase(cases, "valid_array_three", "5b312c322c335d");
    docHexCase(cases, "valid_string_hi", "2257686922");
    docHexCase(cases, "valid_int_123", "313233");
    docHexCase(cases, "valid_bool_true", "74727565");
    docHexCase(cases, "valid_bool_false", "66616c7365");
    docHexCase(cases, "valid_null", "6e756c6c");
    docHexCase(cases, "nested_object_one", "7b2261223a7b2262223a337d7d");
    docHexCase(cases, "nested_array_two", "5b5b312c325d2c5b335d5d");
    docHexCase(cases, "valid_real_neg", "2d312e35");
    docHexCase(cases, "valid_deep_ok", "5b5b5b315d5d5d");
    docHexCase(cases, "valid_object_deep", "7b2261223a7b2262223a7b2263223a317d7d7d");
    docHexCase(cases, "err_single_quoted", "7b2761273a317d");
    docHexCase(cases, "err_array_leading_comma", "5b2c315d");
    docHexCase(cases, "err_object_leading_comma", "7b2c2261223a317d");
    docHexCase(cases, "err_number_dot_only", "2e");
    docHexCase(cases, "err_number_minus_dot", "2d2e35");
    docHexCase(cases, "err_unclosed_object_bracket", "7b5d");
    docHexCase(cases, "err_unclosed_array_brace", "5b7d");
    docHexCase(cases, "err_duplicate_comma", "5b312c2c325d");
    docHexCase(cases, "err_tab_in_number", "31330932");
    docHexCase(cases, "err_newline_in_string_raw", "220a22");
    docHexCase(cases, "err_unicode_low_surrogate_only", "225c7545433022");
    docHexCase(cases, "err_backslash_eof", "225c");
    docHexCase(cases, "cmt_block_after_value", "312f2a632a2f");
    docHexCase(cases, "cmt_line_inside_array", "5b312c0a2f2f0a325d");
    docHexCase(cases, "partial_array_close_only", "5d");
    docHexCase(cases, "partial_object_close_only", "7d");
    docHexCase(cases, "partial_null_prefix", "6e75");
    docHexCase(cases, "num_exp_plus_big", "31652b333030");
    docHexCase(cases, "num_fraction_only", "2e313233");
    docHexCase(cases, "num_trailing_dot", "31322e");
    {
        Json::Value input;
        input["nest"]["open_hex"] = "5b";
        input["nest"]["close_hex"] = "5d";
        input["nest"]["depth"] = 998;
        input["nest"]["core_hex"] = "31";
        appendReaderCase(cases, "depth_998", input);
    }
    {
        Json::Value input;
        input["nest"]["open_hex"] = "5b";
        input["nest"]["close_hex"] = "5d";
        input["nest"]["depth"] = 999;
        input["nest"]["core_hex"] = "31";
        appendReaderCase(cases, "depth_999", input);
    }
    {
        Json::Value input;
        input["nest"]["open_hex"] = "5b";
        input["nest"]["close_hex"] = "5d";
        input["nest"]["depth"] = 1000;
        input["nest"]["core_hex"] = "31";
        appendReaderCase(cases, "depth_1000", input);
    }
    {
        Json::Value input;
        input["nest"]["open_hex"] = "5b";
        input["nest"]["close_hex"] = "5d";
        input["nest"]["depth"] = 1001;
        input["nest"]["core_hex"] = "31";
        appendReaderCase(cases, "depth_1001", input);
    }
    {
        Json::Value input;
        input["nest"]["open_hex"] = "5b";
        input["nest"]["close_hex"] = "5d";
        input["nest"]["depth"] = 1002;
        input["nest"]["core_hex"] = "31";
        appendReaderCase(cases, "depth_1002", input);
    }
}

} // namespace

int main() {
    Json::Value root;
    root["probe"] = "jsoncpp/reader";
    root["upstream"] = "jsoncpp/src/lib_json/json_reader.cpp";
    Json::Value cases(Json::arrayValue);
    registerReaderCases(&cases);
    root["cases"] = cases;
    std::cout << root.toStyledString();
    return 0;
}
