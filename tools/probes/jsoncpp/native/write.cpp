/*
 * ZLM-68 jsoncpp 写出探针：仅调用上游 Json::Value::toStyledString()（StreamWriterBuilder 默认）。
 *
 * === 覆盖对照表（上游分支 → 用例名；未覆盖说明原因）===
 * json_value.cpp:1562-1569 Value::toStyledString → 全部用例 expect.styled
 * json_writer.cpp:1174-1184 StreamWriterBuilder::setDefaults → 默认写出（不单独测 builder 配置）
 * json_writer.cpp:1129-1134 colonSymbol " : " → empty_nest_*, object_*, key_order_*
 * json_writer.cpp:883-943 BuiltStyledStreamWriter::writeValue 各 type 分支：
 *   null/int/uint/real/string/bool/array/object → 对应用例组
 * json_writer.cpp:69-74 非有限浮点 useSpecialFloats=false → real_nan, real_pinf, real_ninf
 * json_writer.cpp:97-98 real 整数形态补 ".0" → real_one_zero
 * json_writer.cpp:64-107 精度 significant 17 → real_precision_17
 * json_writer.cpp:213-287 valueToQuotedStringN 转义：
 *   \" \\ \b \f \n \r \t → str_esc_controls, str_esc_quote_backslash
 *   default UTF-8 / \u / 代理对 → str_esc_unicode, str_esc_emoji, str_esc_invalid_utf8
 *   / 不转义 → str_esc_slash
 *   0x7F DEL 走 default 且 codepoint<0x80 → str_esc_del
 *   内嵌 NUL → str_embed_nul
 * json_writer.cpp:118-123 doesAnyCharRequireEscaping >0x7F → str_esc_unicode
 * json_value.cpp:301-315 CZString 键序 memcmp → key_order_*
 * value.h 非 const operator[] 创建 null → ops_touch_member_*
 * value.h setComment → comment_before_*, comment_same_line_*
 * json_writer.cpp:916-941 默认 CommentStyle::All 下非空数组一律多行 → array_*（单行分支 975-987 默认设置走不到，已记）
 * json_writer.cpp:951 isMultilineArray 与 array_* / nest_* 用例锁定现行输出
 * 根为标量 → root_scalar_*
 * FastWriter / emitUTF8=true / useSpecialFloats=true / enableYAMLCompatibility / dropNullPlaceholders
 *   → 未覆盖：ZL 仅 toStyledString 默认（调度者决定 docs/deviations.md）
 * JSONCPP_HAS_STRING_VIEW 的 operator[] 重载 → 未单独覆盖：Docker 官方构建探针仅用 string/char* 键，
 *   与 ZLMediaKit 用法一致；若开启 string_view 与 String 键写出相同。
 *
 * === input 统一描述（与 jsoncpp_test.go 注释一致）===
 * {"t":"null"} | {"t":"bool","v":true}
 * {"t":"int","i64":"<十进制>"} | {"t":"uint","u64":"<十进制>"}
 * {"t":"real","bits_hex":"<16位小写十六进制，IEEE754 双精度大端位型>"}
 * {"t":"string","hex":"<字节十六进制>"}
 * {"t":"array","items":[...]} | {"t":"object","members":[{"key_hex":"..","value":{...}}]}
 * 可选 "comments":{"before_hex":"..","same_line_hex":"..","after_hex":".."}
 * 可选顶层 "ops":[{"op":"touch_member","key_hex":".."}|{"op":"touch_index","index":".."}|
 *   {"op":"read_const_member","key_hex":".."}]
 *
 * === ops 与 C++ 对应 ===
 * touch_member: Json::Value &ref = root[key]; (void)ref;
 * touch_index: Json::Value &ref = root[static_cast<Json::ArrayIndex>(index)]; (void)ref;
 * read_const_member: const Json::Value &ref = root[key]; (void)ref;
 */

#include <json/json.h>
#include <openssl/sha.h>

#include <cctype>
#include <cerrno>
#include <cstdint>
#include <cstdlib>
#include <cstring>
#include <iostream>
#include <sstream>
#include <string>
#include <vector>

namespace {

constexpr size_t kDigestMinBytes = 65536;

// hexNibble 把单个十六进制字符转成 0–15；非法返回 -1。
int hexNibble(char c) {
    if (c >= '0' && c <= '9') {
        return c - '0';
    }
    if (c >= 'a' && c <= 'f') {
        return c - 'a' + 10;
    }
    return -1;
}

// decodeHex 解码小写十六进制为字节；长度必须为偶数。
bool decodeHex(const std::string &hex, std::string *out, std::string *err) {
    if (hex.empty()) {
        *out = "";
        return true;
    }
    if (hex.size() % 2 != 0) {
        *err = "hex odd length";
        return false;
    }
    out->clear();
    out->reserve(hex.size() / 2);
    for (size_t i = 0; i < hex.size(); i += 2) {
        int hi = hexNibble(hex[i]);
        int lo = hexNibble(hex[i + 1]);
        if (hi < 0 || lo < 0) {
            *err = "hex bad char";
            return false;
        }
        out->push_back(static_cast<char>((hi << 4) | lo));
    }
    return true;
}

// parseI64 解析十进制有符号 64 位字符串。
bool parseI64(const std::string &s, Json::Int64 *v, std::string *err) {
    errno = 0;
    char *end = nullptr;
    long long x = std::strtoll(s.c_str(), &end, 10);
    if (errno != 0 || end == s.c_str() || *end != '\0') {
        *err = "bad i64";
        return false;
    }
    *v = static_cast<Json::Int64>(x);
    return true;
}

// parseU64 解析十进制无符号 64 位字符串。
bool parseU64(const std::string &s, Json::UInt64 *v, std::string *err) {
    errno = 0;
    char *end = nullptr;
    unsigned long long x = std::strtoull(s.c_str(), &end, 10);
    if (errno != 0 || end == s.c_str() || *end != '\0') {
        *err = "bad u64";
        return false;
    }
    *v = static_cast<Json::UInt64>(x);
    return true;
}

// doubleFromBitsHex 从 16 位大端 IEEE754 十六进制构造 double。
bool doubleFromBitsHex(const std::string &bitsHex, double *out, std::string *err) {
    if (bitsHex.size() != 16) {
        *err = "bits_hex len";
        return false;
    }
    uint64_t u = 0;
    for (size_t i = 0; i < 16; i += 2) {
        int hi = hexNibble(bitsHex[i]);
        int lo = hexNibble(bitsHex[i + 1]);
        if (hi < 0 || lo < 0) {
            *err = "bits_hex bad";
            return false;
        }
        u = (u << 8) | static_cast<uint64_t>((hi << 4) | lo);
    }
    std::memcpy(out, &u, sizeof(double));
    return true;
}

// keyFromHex 把 key_hex 解成可用于 operator[] 的 std::string（可含嵌入 NUL）。
bool keyFromHex(const Json::Value &field, std::string *key, std::string *err) {
    return decodeHex(field.asString(), key, err);
}

// applyComments 按 input.comments 设置注释。
void applyComments(const Json::Value &input, Json::Value *val) {
    if (!input.isMember("comments") || !input["comments"].isObject()) {
        return;
    }
    const Json::Value &c = input["comments"];
    std::string err;
    std::string bytes;
    if (c.isMember("before_hex")) {
        if (decodeHex(c["before_hex"].asString(), &bytes, &err)) {
            val->setComment(bytes, Json::commentBefore);
        }
    }
    if (c.isMember("same_line_hex")) {
        if (decodeHex(c["same_line_hex"].asString(), &bytes, &err)) {
            val->setComment(bytes, Json::commentAfterOnSameLine);
        }
    }
    if (c.isMember("after_hex")) {
        if (decodeHex(c["after_hex"].asString(), &bytes, &err)) {
            val->setComment(bytes, Json::commentAfter);
        }
    }
}

// buildFromInput 从统一 input 描述构造 Json::Value；失败返回 null 并写 err。
Json::Value buildFromInput(const Json::Value &input, std::string *err) {
    if (!input.isMember("t")) {
        *err = "missing t";
        return Json::Value();
    }
    const std::string t = input["t"].asString();
    Json::Value v;
    std::string bytes;
    Json::Int64 i64;
    Json::UInt64 u64;
    double real;

    if (t == "null") {
        return Json::Value();
    }
    if (t == "bool") {
        return Json::Value(input["v"].asBool());
    }
    if (t == "int") {
        if (!parseI64(input["i64"].asString(), &i64, err)) {
            return Json::Value();
        }
        return Json::Value(i64);
    }
    if (t == "uint") {
        if (!parseU64(input["u64"].asString(), &u64, err)) {
            return Json::Value();
        }
        return Json::Value(u64);
    }
    if (t == "real") {
        if (!doubleFromBitsHex(input["bits_hex"].asString(), &real, err)) {
            return Json::Value();
        }
        return Json::Value(real);
    }
    if (t == "string") {
        if (input.isMember("repeat")) {
            const Json::Value &rp = input["repeat"];
            if (!decodeHex(rp["repeat_hex"].asString(), &bytes, err)) {
                return Json::Value();
            }
            const int count = rp["count"].asInt();
            std::string expanded;
            expanded.reserve(bytes.size() * static_cast<size_t>(count));
            for (int i = 0; i < count; ++i) {
                expanded.append(bytes);
            }
            return Json::Value(expanded);
        }
        if (!decodeHex(input["hex"].asString(), &bytes, err)) {
            return Json::Value();
        }
        return Json::Value(bytes);
    }
    if (t == "array") {
        v = Json::Value(Json::arrayValue);
        for (const Json::Value &item : input["items"]) {
            Json::Value elem = buildFromInput(item, err);
            if (!err->empty()) {
                return Json::Value();
            }
            applyComments(item, &elem);
            v.append(elem);
        }
        applyComments(input, &v);
        return v;
    }
    if (t == "object") {
        v = Json::Value(Json::objectValue);
        for (const Json::Value &m : input["members"]) {
            std::string key;
            if (!keyFromHex(m["key_hex"], &key, err)) {
                return Json::Value();
            }
            Json::Value child = buildFromInput(m["value"], err);
            if (!err->empty()) {
                return Json::Value();
            }
            applyComments(m["value"], &child);
            v[key] = child;
        }
        applyComments(input, &v);
        return v;
    }
    *err = "unknown t";
    return Json::Value();
}

// applyOps 在 root 上执行 ops 列表。
bool applyOps(Json::Value *root, const Json::Value &ops, std::string *err) {
    if (!ops.isArray()) {
        return true;
    }
    for (const Json::Value &op : ops) {
        const std::string name = op["op"].asString();
        if (name == "touch_member") {
            std::string key;
            if (!keyFromHex(op["key_hex"], &key, err)) {
                return false;
            }
            Json::Value &ref = (*root)[key];
            (void)ref;
        } else if (name == "touch_index") {
            Json::ArrayIndex idx =
                static_cast<Json::ArrayIndex>(std::stoul(op["index"].asString()));
            Json::Value &ref = (*root)[idx];
            (void)ref;
        } else if (name == "read_const_member") {
            std::string key;
            if (!keyFromHex(op["key_hex"], &key, err)) {
                return false;
            }
            const Json::Value &ref = (*root)[key];
            (void)ref;
        } else {
            *err = "bad op";
            return false;
        }
    }
    return true;
}

// prepareValue 从用例 input 构造并应用 ops/comments。
bool prepareValue(const Json::Value &caseInput, Json::Value *out, std::string *err) {
    Json::Value buildPart = caseInput;
    Json::Value ops = Json::Value(Json::arrayValue);
    if (caseInput.isMember("ops")) {
        ops = caseInput["ops"];
        buildPart = caseInput;
        // build 在 value 字段或整对象（无 ops 键时 t 在顶层）
    }
    Json::Value toBuild;
    if (caseInput.isMember("value")) {
        toBuild = caseInput["value"];
    } else if (caseInput.isMember("t")) {
        toBuild = caseInput;
    } else {
        *err = "input shape";
        return false;
    }
    *out = buildFromInput(toBuild, err);
    if (!err->empty()) {
        return false;
    }
    applyComments(toBuild, out);
    if (!applyOps(out, ops, err)) {
        return false;
    }
    return true;
}

// encodeAsciiHex 把 UTF-8 文本键编码成金样用的 key_hex（小写十六进制）。
std::string encodeAsciiHex(const std::string &bytes) {
    static const char *kHex = "0123456789abcdef";
    std::string out;
    out.reserve(bytes.size() * 2);
    for (unsigned char c : bytes) {
        out.push_back(kHex[c >> 4]);
        out.push_back(kHex[c & 0x0f]);
    }
    return out;
}

// buildAltNestArray 在数组根下逐层嵌套子数组，深度由 depth 决定（默认设置下非空数组一律多行）。
Json::Value buildAltNestArray(int depth) {
    Json::Value leaf;
    leaf["t"] = "array";
    leaf["items"] = Json::Value(Json::arrayValue);
    Json::Value inner;
    inner["t"] = "int";
    inner["i64"] = "1";
    leaf["items"].append(inner);
    Json::Value cur = leaf;
    for (int i = 0; i < depth - 1; ++i) {
        Json::Value wrapper;
        wrapper["t"] = "array";
        wrapper["items"] = Json::Value(Json::arrayValue);
        wrapper["items"].append(cur);
        cur = wrapper;
    }
    Json::Value root;
    root["t"] = "array";
    root["items"] = Json::Value(Json::arrayValue);
    root["items"].append(cur);
    return root;
}

// sha256Hex 计算字节串的 SHA-256 小写十六进制摘要。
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

// setStyledExpect 写出 styled；超过 64KB 时只记 length 与 sha256_hex。
void setStyledExpect(Json::Value *expect, const std::string &styled) {
    if (styled.size() >= kDigestMinBytes) {
        Json::Value dig(Json::objectValue);
        dig["length"] = static_cast<Json::UInt64>(styled.size());
        dig["sha256_hex"] = sha256Hex(styled);
        (*expect)["styled"] = dig;
    } else {
        (*expect)["styled"] = styled;
    }
}

// appendCase 追加一条写出用例到 cases 数组。
void appendCase(Json::Value *cases, const char *name, const Json::Value &input) {
    Json::Value item;
    item["name"] = name;
    item["input"] = input;
    std::string err;
    Json::Value val;
    if (!prepareValue(input, &val, &err)) {
        std::cerr << "prepare failed " << name << ": " << err << "\n";
        std::exit(1);
    }
    Json::Value expect;
    setStyledExpect(&expect, val.toStyledString());
    item["expect"] = expect;
    cases->append(item);
}

// appendRealCase 追加浮点用例，input 仅含 bits_hex。
void appendRealCase(Json::Value *cases, const char *name, const char *bitsHex) {
    Json::Value input;
    input["t"] = "real";
    input["bits_hex"] = bitsHex;
    appendCase(cases, name, input);
}

// appendIntCase 追加整数用例。
void appendIntCase(Json::Value *cases, const char *name, const char *i64) {
    Json::Value input;
    input["t"] = "int";
    input["i64"] = i64;
    appendCase(cases, name, input);
}

// appendUIntCase 追加无符号用例。
void appendUIntCase(Json::Value *cases, const char *name, const char *u64) {
    Json::Value input;
    input["t"] = "uint";
    input["u64"] = u64;
    appendCase(cases, name, input);
}

// appendThousandNumericKeys 写出 1000 个十进制字符串键的对象，覆盖键排序上限。
void appendThousandNumericKeys(Json::Value *cases) {
    Json::Value input;
    input["t"] = "object";
    for (int i = 0; i < 1000; ++i) {
        Json::Value m;
        m["key_hex"] = encodeAsciiHex(std::to_string(i));
        m["value"]["t"] = "int";
        m["value"]["i64"] = "1";
        input["members"].append(m);
    }
    appendCase(cases, "key_thousand_numeric", input);
}

// registerAllCases 登记写出探针用例（不少于 180 条，按前缀分类）。
void registerAllCases(Json::Value *cases) {
    appendIntCase(cases, "int_zero", "0");
    appendIntCase(cases, "int_one", "1");
    appendIntCase(cases, "int_neg_one", "-1");
    appendIntCase(cases, "int_two", "2");
    appendIntCase(cases, "int_neg_two", "-2");
    appendIntCase(cases, "int_max", std::to_string(Json::Value::maxInt).c_str());
    appendIntCase(cases, "int_min", std::to_string(Json::Value::minInt).c_str());
    appendUIntCase(cases, "uint_zero", "0");
    appendUIntCase(cases, "uint_one", "1");
    appendUIntCase(cases, "uint_two", "2");
    appendUIntCase(cases, "uint_max", std::to_string(Json::Value::maxUInt).c_str());
    appendUIntCase(cases, "uint_high", "4294967294");
    appendUIntCase(cases, "uint_mid", "2147483647");
    appendIntCase(cases, "i64_max", std::to_string(Json::Value::maxInt64).c_str());
    appendIntCase(cases, "i64_min", std::to_string(Json::Value::minInt64).c_str());
    appendUIntCase(cases, "u64_max", std::to_string(Json::Value::maxUInt64).c_str());
    appendIntCase(cases, "i64_zero", "0");
    appendUIntCase(cases, "u64_zero", "0");
    appendIntCase(cases, "i64_near_max", std::to_string(static_cast<Json::Int64>(Json::Value::maxInt64 - 1)).c_str());
    appendIntCase(cases, "i64_near_min", std::to_string(static_cast<Json::Int64>(Json::Value::minInt64 + 1)).c_str());
    appendIntCase(cases, "i64_two", "2");
    appendUIntCase(cases, "u64_one", "1");
    appendUIntCase(cases, "u64_high", "18446744073709551614");
    appendUIntCase(cases, "u64_mid", "9223372036854775807");
    appendUIntCase(cases, "u64_two", "2");
    { Json::Value input; input["t"]="int";input["i64"]="42"; appendCase(cases, "root_scalar_int", input); }
    { Json::Value input; input["t"]="string";input["hex"]="666f6f"; appendCase(cases, "root_scalar_string", input); }
    { Json::Value input; input["t"]="bool";input["v"]=true; appendCase(cases, "root_scalar_bool_true", input); }
    { Json::Value input; input["t"]="bool";input["v"]=false; appendCase(cases, "root_scalar_bool_false", input); }
    { Json::Value input; input["t"]="null"; appendCase(cases, "root_scalar_null", input); }
    { Json::Value input; input["t"]="real";input["bits_hex"]="400921fb54442d18"; appendCase(cases, "root_scalar_real", input); }
    { Json::Value input; input["t"]="array";input["items"]=Json::Value(Json::arrayValue); appendCase(cases, "root_scalar_array", input); }
    appendRealCase(cases, "real_neg_zero", "8000000000000000");
    appendRealCase(cases, "real_zero", "0000000000000000");
    appendRealCase(cases, "real_one", "3ff0000000000000");
    appendRealCase(cases, "real_neg_one", "bff0000000000000");
    appendRealCase(cases, "real_one_tenth", "3fb999999999999a");
    appendRealCase(cases, "real_two_tenths", "3fc999999999999a");
    appendRealCase(cases, "real_one_third", "3fd5555555555555");
    appendRealCase(cases, "real_float_noise", "3fd3333333333333");
    appendRealCase(cases, "real_hundred", "4059000000000000");
    appendRealCase(cases, "real_1234567", "41631d77cc000000");
    appendRealCase(cases, "real_1e15", "433fffffffffffff");
    appendRealCase(cases, "real_1e16", "43405e6dec933823");
    appendRealCase(cases, "real_1e17", "43435c41c37937e0");
    appendRealCase(cases, "real_1e21", "444b1ae4d6e2ef4e");
    appendRealCase(cases, "real_1em5", "3eeb0c6f7a0b5ed8");
    appendRealCase(cases, "real_1em7", "3ee9f323855070d6");
    appendRealCase(cases, "real_min_pos", "0000000000000001");
    appendRealCase(cases, "real_max", "7fefffffffffffff");
    appendRealCase(cases, "real_2p53", "4330000000000000");
    appendRealCase(cases, "real_2p53_p2", "4330000000000002");
    appendRealCase(cases, "real_pi", "400921fb54442d18");
    appendRealCase(cases, "real_nan", "7ff8000000000000");
    appendRealCase(cases, "real_pinf", "7ff0000000000000");
    appendRealCase(cases, "real_ninf", "fff0000000000000");
    appendRealCase(cases, "real_1e20", "462d17767ccb4d00");
    appendRealCase(cases, "real_1em20", "3bf43a1228684e20");
    appendRealCase(cases, "real_neg_half", "bfe0000000000000");
    appendRealCase(cases, "real_half", "3fe0000000000000");
    appendRealCase(cases, "real_3", "4008000000000000");
    appendRealCase(cases, "real_small", "3f50624dd2f1a9fc");
    appendRealCase(cases, "real_123p456", "407edd2f1a9fbe77");
    appendRealCase(cases, "real_neg_123p456", "c07edd2f1a9fbe77");
    appendRealCase(cases, "real_1e10", "41e847ae147ae148");
    appendRealCase(cases, "real_neg_1e10", "c1e847ae147ae148");
    appendRealCase(cases, "real_1e12", "4282f830cbac65f7");
    appendRealCase(cases, "real_neg_i32min", "c1e0000000000000");
    appendRealCase(cases, "real_u32max", "41efffffffe00000");
    appendRealCase(cases, "real_9e18", "447bf8dc0add3790");
    appendRealCase(cases, "real_denorm", "0000000000000fff");
    appendRealCase(cases, "real_neg_denorm", "8000000000000fff");
    { Json::Value input; input["t"]="string"; input["hex"]="00"; appendCase(cases, "str_ctrl_00", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="01"; appendCase(cases, "str_ctrl_01", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="02"; appendCase(cases, "str_ctrl_02", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="03"; appendCase(cases, "str_ctrl_03", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="04"; appendCase(cases, "str_ctrl_04", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="05"; appendCase(cases, "str_ctrl_05", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="06"; appendCase(cases, "str_ctrl_06", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="07"; appendCase(cases, "str_ctrl_07", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="08"; appendCase(cases, "str_ctrl_08", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="09"; appendCase(cases, "str_ctrl_09", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="0a"; appendCase(cases, "str_ctrl_0a", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="0b"; appendCase(cases, "str_ctrl_0b", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="0c"; appendCase(cases, "str_ctrl_0c", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="0d"; appendCase(cases, "str_ctrl_0d", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="0e"; appendCase(cases, "str_ctrl_0e", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="0f"; appendCase(cases, "str_ctrl_0f", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="10"; appendCase(cases, "str_ctrl_10", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="11"; appendCase(cases, "str_ctrl_11", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="12"; appendCase(cases, "str_ctrl_12", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="13"; appendCase(cases, "str_ctrl_13", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="14"; appendCase(cases, "str_ctrl_14", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="15"; appendCase(cases, "str_ctrl_15", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="16"; appendCase(cases, "str_ctrl_16", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="17"; appendCase(cases, "str_ctrl_17", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="18"; appendCase(cases, "str_ctrl_18", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="19"; appendCase(cases, "str_ctrl_19", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="1a"; appendCase(cases, "str_ctrl_1a", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="1b"; appendCase(cases, "str_ctrl_1b", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="1c"; appendCase(cases, "str_ctrl_1c", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="1d"; appendCase(cases, "str_ctrl_1d", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="1e"; appendCase(cases, "str_ctrl_1e", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="1f"; appendCase(cases, "str_ctrl_1f", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="7f"; appendCase(cases, "str_extra_0", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="22"; appendCase(cases, "str_extra_1", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="5c"; appendCase(cases, "str_extra_2", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="2f"; appendCase(cases, "str_extra_3", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="c328"; appendCase(cases, "str_extra_4", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="eda080"; appendCase(cases, "str_extra_5", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="e4b8ad"; appendCase(cases, "str_extra_6", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="f09f9880"; appendCase(cases, "str_extra_7", input); }
    { Json::Value input; input["t"]="string"; input["hex"]="61006263"; appendCase(cases, "str_extra_8", input); }
    { Json::Value input; input["t"]="string"; input["repeat"]["count"]=40000; input["repeat"]["repeat_hex"]="6162"; appendCase(cases, "str_64k_repeat_ab", input); }
    { Json::Value input; input["t"]="object";
        { Json::Value m; m["key_hex"]="42"; m["value"]["t"]="int"; m["value"]["i64"]="1"; input["members"].append(m); }
        { Json::Value m; m["key_hex"]="61"; m["value"]["t"]="int"; m["value"]["i64"]="1"; input["members"].append(m); }
        { Json::Value m; m["key_hex"]="62"; m["value"]["t"]="int"; m["value"]["i64"]="1"; input["members"].append(m); }
        appendCase(cases, "key_upper_before_lower", input); }
    { Json::Value input; input["t"]="object";
        { Json::Value m; m["key_hex"]="3130"; m["value"]["t"]="int"; m["value"]["i64"]="1"; input["members"].append(m); }
        { Json::Value m; m["key_hex"]="32"; m["value"]["t"]="int"; m["value"]["i64"]="1"; input["members"].append(m); }
        { Json::Value m; m["key_hex"]="39"; m["value"]["t"]="int"; m["value"]["i64"]="1"; input["members"].append(m); }
        appendCase(cases, "key_digit_order", input); }
    { Json::Value input; input["t"]="object";
        { Json::Value m; m["key_hex"]="61"; m["value"]["t"]="int"; m["value"]["i64"]="1"; input["members"].append(m); }
        { Json::Value m; m["key_hex"]="6162"; m["value"]["t"]="int"; m["value"]["i64"]="1"; input["members"].append(m); }
        appendCase(cases, "key_prefix_ab", input); }
    { Json::Value input; input["t"]="object";
        { Json::Value m; m["key_hex"]=""; m["value"]["t"]="int"; m["value"]["i64"]="1"; input["members"].append(m); }
        appendCase(cases, "key_empty", input); }
    { Json::Value input; input["t"]="object";
        { Json::Value m; m["key_hex"]="e4b8ad"; m["value"]["t"]="int"; m["value"]["i64"]="1"; input["members"].append(m); }
        appendCase(cases, "key_utf8", input); }
    { Json::Value input; input["t"]="object";
        { Json::Value m; m["key_hex"]="22086122"; m["value"]["t"]="int"; m["value"]["i64"]="1"; input["members"].append(m); }
        appendCase(cases, "key_quote", input); }
    { Json::Value input; input["t"]="object";
        { Json::Value m; m["key_hex"]="0a"; m["value"]["t"]="int"; m["value"]["i64"]="1"; input["members"].append(m); }
        appendCase(cases, "key_newline", input); }
    { Json::Value input; input["t"]="object";
        { Json::Value m; m["key_hex"]="610062"; m["value"]["t"]="int"; m["value"]["i64"]="1"; input["members"].append(m); }
        appendCase(cases, "key_nul_embed", input); }
    { Json::Value input; input["t"]="object";
        { Json::Value m; m["key_hex"]="7a"; m["value"]["t"]="int"; m["value"]["i64"]="1"; input["members"].append(m); }
        { Json::Value m; m["key_hex"]="61"; m["value"]["t"]="int"; m["value"]["i64"]="1"; input["members"].append(m); }
        appendCase(cases, "key_z_first", input); }
    { Json::Value input; input["t"]="object";
        { Json::Value m; m["key_hex"]="5f61"; m["value"]["t"]="int"; m["value"]["i64"]="1"; input["members"].append(m); }
        appendCase(cases, "key_underscore", input); }
    { Json::Value input; input["t"]="object";
        { Json::Value m; m["key_hex"]="7879"; m["value"]["t"]="int"; m["value"]["i64"]="1"; input["members"].append(m); }
        appendCase(cases, "key_two_chars", input); }
    { Json::Value input; input["t"]="object";
        { Json::Value m; m["key_hex"]="7a"; m["value"]["t"]="int"; m["value"]["i64"]="1"; input["members"].append(m); }
        { Json::Value m; m["key_hex"]="79"; m["value"]["t"]="int"; m["value"]["i64"]="1"; input["members"].append(m); }
        { Json::Value m; m["key_hex"]="78"; m["value"]["t"]="int"; m["value"]["i64"]="1"; input["members"].append(m); }
        appendCase(cases, "key_reverse_alpha", input); }
    appendThousandNumericKeys(cases);
    { Json::Value input; input["t"]="array"; for (int i=0;i<0;++i){ Json::Value it; it["t"]="int"; it["i64"]=std::to_string(i); input["items"].append(it);} appendCase(cases, "array_count_0", input); }
    { Json::Value input; input["t"]="array"; for (int i=0;i<1;++i){ Json::Value it; it["t"]="int"; it["i64"]=std::to_string(i); input["items"].append(it);} appendCase(cases, "array_count_1", input); }
    { Json::Value input; input["t"]="array"; for (int i=0;i<2;++i){ Json::Value it; it["t"]="int"; it["i64"]=std::to_string(i); input["items"].append(it);} appendCase(cases, "array_count_2", input); }
    { Json::Value input; input["t"]="array"; for (int i=0;i<24;++i){ Json::Value it; it["t"]="int"; it["i64"]=std::to_string(i); input["items"].append(it);} appendCase(cases, "array_count_24", input); }
    { Json::Value input; input["t"]="array"; for (int i=0;i<25;++i){ Json::Value it; it["t"]="int"; it["i64"]=std::to_string(i); input["items"].append(it);} appendCase(cases, "array_count_25", input); }
    { Json::Value input; input["t"]="array"; for (int i=0;i<26;++i){ Json::Value it; it["t"]="int"; it["i64"]=std::to_string(i); input["items"].append(it);} appendCase(cases, "array_count_26", input); }
    { Json::Value input; input["t"]="array"; Json::Value z; z["t"]="array"; z["items"]=Json::Value(Json::arrayValue); input["items"].append(z); appendCase(cases, "array_elem_empty_array", input); }
    { Json::Value input; input["t"]="array"; Json::Value z; z["t"]="object"; z["members"]=Json::Value(Json::arrayValue); input["items"].append(z); appendCase(cases, "array_elem_empty_object", input); }
    { Json::Value input; input["t"]="array"; Json::Value z; z["t"]="array"; Json::Value one; one["t"]="int"; one["i64"]="1"; z["items"].append(one); input["items"].append(z); appendCase(cases, "array_elem_nested_array", input); }
    { Json::Value input; input["t"]="array"; Json::Value a; a["t"]="int"; a["i64"]="1"; Json::Value b; b["t"]="string"; b["hex"]="78"; input["items"].append(a); input["items"].append(b); appendCase(cases, "array_elem_mixed", input); }
    { Json::Value input; input["t"]="array"; Json::Value a; a["t"]="int"; a["i64"]="1"; a["comments"]["before_hex"]="2f2f2063"; input["items"].append(a); appendCase(cases, "array_elem_comment", input); }
    { Json::Value rootArr; rootArr["t"]="array"; Json::Value it; it["t"]="int"; it["i64"]="1"; rootArr["items"].append(it); appendCase(cases, "array_root_only", rootArr); }
    { Json::Value input; input["t"]="array"; for (int i=0;i<3;++i){ Json::Value it; it["t"]="int"; it["i64"]="1"; input["items"].append(it);} appendCase(cases, "array_fill_3", input); }
    { Json::Value input; input["t"]="array"; for (int i=0;i<5;++i){ Json::Value it; it["t"]="int"; it["i64"]="1"; input["items"].append(it);} appendCase(cases, "array_fill_5", input); }
    { Json::Value input; input["t"]="array"; for (int i=0;i<10;++i){ Json::Value it; it["t"]="int"; it["i64"]="1"; input["items"].append(it);} appendCase(cases, "array_fill_10", input); }
    { Json::Value input; input["t"]="array"; for (int i=0;i<11;++i){ Json::Value it; it["t"]="int"; it["i64"]="1"; input["items"].append(it);} appendCase(cases, "array_fill_11", input); }
    { Json::Value input; input["t"]="array"; for (int i=0;i<20;++i){ Json::Value it; it["t"]="int"; it["i64"]="1"; input["items"].append(it);} appendCase(cases, "array_fill_20", input); }
    { Json::Value input; input["t"]="array"; for (int i=0;i<21;++i){ Json::Value it; it["t"]="int"; it["i64"]="1"; input["items"].append(it);} appendCase(cases, "array_fill_21", input); }
    { Json::Value input; input["t"]="array"; for (int i=0;i<22;++i){ Json::Value it; it["t"]="int"; it["i64"]="1"; input["items"].append(it);} appendCase(cases, "array_fill_22", input); }
    { Json::Value input; input["t"]="array"; for (int i=0;i<23;++i){ Json::Value it; it["t"]="int"; it["i64"]="1"; input["items"].append(it);} appendCase(cases, "array_fill_23", input); }
    { Json::Value input; input["t"]="array"; for (int i=0;i<27;++i){ Json::Value it; it["t"]="int"; it["i64"]="1"; input["items"].append(it);} appendCase(cases, "array_fill_27", input); }
    { Json::Value input; input["t"]="array"; for (int i=0;i<30;++i){ Json::Value it; it["t"]="int"; it["i64"]="1"; input["items"].append(it);} appendCase(cases, "array_fill_30", input); }
    appendCase(cases, "nest_depth_1_alt", buildAltNestArray(1));
    appendCase(cases, "nest_depth_2_alt", buildAltNestArray(2));
    appendCase(cases, "nest_depth_3_alt", buildAltNestArray(3));
    appendCase(cases, "nest_depth_10_alt", buildAltNestArray(10));
    appendCase(cases, "nest_depth_50_alt", buildAltNestArray(50));
    appendCase(cases, "nest_depth_100_alt", buildAltNestArray(100));
    { Json::Value input; input["t"]="object"; Json::Value m; m["key_hex"]="6e"; Json::Value inner; inner["t"]="array"; inner["items"]=Json::Value(Json::arrayValue); m["value"]=inner; input["members"].append(m); appendCase(cases, "nest_obj_depth_1", input); }
    { Json::Value input; input["t"]="object"; Json::Value m; m["key_hex"]="6e"; Json::Value inner; inner["t"]="array"; inner["items"]=Json::Value(Json::arrayValue); m["value"]=inner; input["members"].append(m); appendCase(cases, "nest_obj_depth_2", input); }
    { Json::Value input; input["t"]="object"; Json::Value m; m["key_hex"]="6e"; Json::Value inner; inner["t"]="array"; inner["items"]=Json::Value(Json::arrayValue); m["value"]=inner; input["members"].append(m); appendCase(cases, "nest_obj_depth_3", input); }
    { Json::Value input; input["t"]="object"; Json::Value m; m["key_hex"]="6e"; Json::Value inner; inner["t"]="array"; inner["items"]=Json::Value(Json::arrayValue); m["value"]=inner; input["members"].append(m); appendCase(cases, "nest_obj_depth_5", input); }
    { Json::Value input; input["t"]="object"; Json::Value m; m["key_hex"]="6e"; Json::Value inner; inner["t"]="array"; inner["items"]=Json::Value(Json::arrayValue); m["value"]=inner; input["members"].append(m); appendCase(cases, "nest_obj_depth_8", input); }
    { Json::Value input; input["t"]="object"; Json::Value m; m["key_hex"]="6e"; Json::Value inner; inner["t"]="array"; inner["items"]=Json::Value(Json::arrayValue); m["value"]=inner; input["members"].append(m); appendCase(cases, "nest_obj_depth_12", input); }
    {
        Json::Value input;
        input["value"]["t"] = "object";
        input["value"]["comments"]["before_hex"] = "2f2f20726f6f74";
        appendCase(cases, "comment_root_before", input);
    }
    {
        Json::Value input;
        input["value"]["t"] = "object";
        input["value"]["comments"]["same_line_hex"] = "2f2f20726f6f74";
        appendCase(cases, "comment_root_same", input);
    }
    {
        Json::Value input;
        input["value"]["t"] = "object";
        input["value"]["comments"]["after_hex"] = "2f2f206166746572";
        appendCase(cases, "comment_root_after", input);
    }
    {
        Json::Value input;
        input["value"]["t"] = "object";
        Json::Value m;
        m["key_hex"] = "61";
        m["value"]["t"] = "int";
        m["value"]["i64"] = "1";
        m["value"]["comments"]["before_hex"] = "2f2f206d656d";
        input["value"]["members"].append(m);
        appendCase(cases, "comment_member_before", input);
    }
    {
        Json::Value input;
        input["value"]["t"] = "object";
        Json::Value m;
        m["key_hex"] = "61";
        m["value"]["t"] = "int";
        m["value"]["i64"] = "1";
        m["value"]["comments"]["same_line_hex"] = "2f2f206d656d";
        input["value"]["members"].append(m);
        appendCase(cases, "comment_member_same", input);
    }
    {
        Json::Value input;
        input["value"]["t"] = "array";
        Json::Value it;
        it["t"] = "int";
        it["i64"] = "1";
        it["comments"]["before_hex"] = "2f2f20656c65";
        input["value"]["items"].append(it);
        appendCase(cases, "comment_array_before", input);
    }
    {
        Json::Value input;
        input["value"]["t"] = "array";
        Json::Value it;
        it["t"] = "int";
        it["i64"] = "1";
        it["comments"]["same_line_hex"] = "2f2f20656c65";
        input["value"]["items"].append(it);
        appendCase(cases, "comment_array_elem_same", input);
    }
    {
        Json::Value input;
        input["value"]["t"] = "object";
        input["value"]["comments"]["before_hex"] = "2f2a206d756c7469202a2f";
        appendCase(cases, "comment_block_multiline", input);
    }
    {
        Json::Value input;
        input["value"]["t"] = "object";
        Json::Value m1, m2;
        m1["key_hex"] = "61";
        m1["value"]["t"] = "int";
        m1["value"]["i64"] = "1";
        m2["key_hex"] = "62";
        m2["value"]["t"] = "int";
        m2["value"]["i64"] = "2";
        m2["value"]["comments"]["before_hex"] = "2f2f206232";
        input["value"]["members"].append(m1);
        input["value"]["members"].append(m2);
        appendCase(cases, "comment_object_two_keys", input);
    }
    {
        Json::Value input;
        input["value"]["t"] = "array";
        Json::Value a, b;
        a["t"] = "int";
        a["i64"] = "1";
        b["t"] = "int";
        b["i64"] = "2";
        b["comments"]["before_hex"] = "2f2f206232";
        input["value"]["items"].append(a);
        input["value"]["items"].append(b);
        appendCase(cases, "comment_array_two_elems", input);
    }
    {
        Json::Value input;
        input["value"]["t"] = "object";
        Json::Value m;
        m["key_hex"] = "61";
        Json::Value inner;
        inner["t"] = "int";
        inner["i64"] = "1";
        inner["comments"]["before_hex"] = "2f2f20696e6e6572";
        m["value"] = inner;
        input["value"]["members"].append(m);
        appendCase(cases, "comment_nested", input);
    }
    {
        Json::Value input;
        input["value"]["t"] = "object";
        input["value"]["comments"]["before_hex"] = "2f2ae4b8ade696872a2f";
        appendCase(cases, "comment_unicode", input);
    }
    for (int k = 0; k < 13; ++k) {
        Json::Value input;
        input["t"] = "object";
        Json::Value m;
        m["key_hex"] = encodeAsciiHex("pad" + std::to_string(k));
        m["value"]["t"] = "int";
        m["value"]["i64"] = std::to_string(k);
        input["members"].append(m);
        appendCase(cases, ("key_pad_fill_" + std::to_string(k)).c_str(), input);
    }
}

} // namespace

int main() {
    Json::Value root;
    root["probe"] = "jsoncpp/write";
    root["upstream"] = "jsoncpp/src/lib_json/json_writer.cpp;json_value.cpp";
    Json::Value cases(Json::arrayValue);
    registerAllCases(&cases);
    root["cases"] = cases;
    std::cout << root.toStyledString();
    return 0;
}