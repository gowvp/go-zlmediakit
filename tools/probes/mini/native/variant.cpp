/*
 * ZLM-67 配置值转换探针：调用上游 toolkit::variant 的 as<T>()，T 取 ZLMediaKit 里 GET_CONFIG 实际用到的类型。
 *
 * input：  value_hex   配置值的字节
 * expect： 每种类型一个字段，值的写法：
 *            bool    → "true" / "false"
 *            整数    → 十进制字符串（有符号 i64，无符号 u64，字符串避免超过 2^53 丢精度）
 *            float / double → IEEE754 位型的小写十六进制（bits_hex，float 8 位、double 16 位）
 *            string  → 原样字节的小写十六进制
 *          这样 Go 测试只读字符串，不用关心 JSON 数字精度。
 */

#include <json/json.h>

#include <cstdint>
#include <cstring>
#include <iostream>
#include <string>
#include <vector>

#include "Util/mini.h"

using namespace toolkit;

namespace {

std::string toHex(const std::string &s) {
    static const char *kHex = "0123456789abcdef";
    std::string out;
    for (unsigned char c : s) {
        out.push_back(kHex[c >> 4]);
        out.push_back(kHex[c & 0x0f]);
    }
    return out;
}

std::string bitsHex(uint64_t bits, int digits) {
    static const char *kHex = "0123456789abcdef";
    std::string out(digits, '0');
    for (int i = digits - 1; i >= 0; --i) {
        out[i] = kHex[bits & 0xf];
        bits >>= 4;
    }
    return out;
}

std::string floatHex(float f) {
    uint32_t b;
    std::memcpy(&b, &f, sizeof(b));
    return bitsHex(b, 8);
}

std::string doubleHex(double d) {
    uint64_t b;
    std::memcpy(&b, &d, sizeof(b));
    return bitsHex(b, 16);
}

Json::Value convert(const std::string &raw) {
    variant v(raw);
    Json::Value e;
    e["bool"] = v.as<bool>() ? "true" : "false";
    e["uint8"] = std::to_string(static_cast<unsigned>(v.as<uint8_t>()));
    e["uint16"] = std::to_string(static_cast<unsigned>(v.as<uint16_t>()));
    e["int"] = std::to_string(v.as<int>());
    e["uint32"] = std::to_string(v.as<uint32_t>());
    e["int64"] = std::to_string(v.as<int64_t>());
    e["uint64"] = std::to_string(v.as<uint64_t>());
    e["float_bits_hex"] = floatHex(v.as<float>());
    e["double_bits_hex"] = doubleHex(v.as<double>());
    e["string_hex"] = toHex(v.as<std::string>());
    return e;
}

}  // namespace

int main() {
    const std::vector<std::string> values = {
        "", " ", "0", "1", "2", "-1", "7", " 7", "7 ", "\t7", "007", "12abc", "abc", "1.5", "-1.5", "1e3", "1E3",
        "0x10", "010", "+5", "+", "-", "true", "TRUE", "True", "tRuE", "false", "False", "FALSE", "yes", "no",
        "on", "off", "t", "f", "y", "n", "255", "256", "257", "300", "-255", "-256", "65535", "65536", "65537",
        "-65536", "2147483647", "2147483648", "-2147483648", "-2147483649", "4294967295", "4294967296",
        "-4294967295", "9223372036854775807", "9223372036854775808", "-9223372036854775808",
        "-9223372036854775809", "18446744073709551615", "18446744073709551616", "99999999999999999999",
        "1.0", "0.5", ".5", "5.", "-0.0", "0.1", "3.14159", "1e10", "1e-10", "1e38", "1e39", "1e308", "1e309",
        "1e400", "inf", "-inf", "nan", "infinity", "1,5", "1;2", "10.0", "15000", "1 2", "1\n2",
        "\xef\xbc\x91", "\xe4\xb8\xad", "true1", "1true", "truee", "falsee", "0 ", "00", "-0", "0.0.0",
        "::", "0.0.0.0", "127.0.0.1", "./www", "%s -i %s",
        "1e", "1e+", "1e-", "1.5.5", "1..", "-.5", "+.5e1", "0x1p3", "1_000", "1e5e3", "1e5.3", ".", "-", "e5",
        "1e-400", "4.9e-324", "1.7976931348623157e308", "3.4028235e38", "3.5e38", "1.17549435e-38", "-1e39",
        " \t\n1", "\v\f\r2", "+1", "+0", "-1e1", "2 ", "1\t", "0.9999999", "16777217", "16777216.5",
        "4503599627370497", "9007199254740993", "123456789.123456789", "00000000000000000000000001",
        "0000000000000000000000000000000000000000000", "-00000000000000000000000000000000000001",
        "2147483647.9", "2147483648.0", "TRUE ", " true", "true\n", "tru", "-true",
    };
    Json::Value root;
    root["probe"] = "mini/variant";
    root["upstream"] = "ZLToolKit/src/Util/mini.h, ZLToolKit/src/Util/mini.cpp";
    Json::Value cases(Json::arrayValue);
    for (size_t i = 0; i < values.size(); ++i) {
        Json::Value c;
        c["name"] = "v" + std::to_string(i);
        Json::Value in;
        in["value_hex"] = toHex(values[i]);
        c["input"] = in;
        c["expect"] = convert(values[i]);
        cases.append(c);
    }
    root["cases"] = cases;
    std::cout << root.toStyledString();
    return 0;
}
