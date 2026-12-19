/*
 * ZLM-21 命令行切分探针：调用上游 parse_shell_like，把一条命令行字符串切成参数列表。
 * 上游用它把 ffmpeg.snap、ffmpeg.cmd 模板展开后的整条命令切成 execv 的参数。
 *
 * input：  text_hex       命令行文本的字节（小写十六进制）
 * expect： ok              是否切分成功
 *          error_msg_hex   失败时的错误信息（字节）；成功时为空串
 *          error_pos       失败时的位置（字节下标）；成功时为 0
 *          args_hex        切分出的参数，每个是字节的小写十六进制（参数里可以含 0 字节）
 *
 * 语料里同时放了「按规则会成功」和「会失败」的例子，还有上游实现里会让人意外的写法：
 * 空引号对不产生参数、\x 后面不是十六进制时会吞掉 x、结尾处的 \x 会多出一个 0 字节、
 * 反斜杠加换行在任何状态下都被吃掉、\r 不算空白等。
 */

#include <json/json.h>

#include <iostream>
#include <string>
#include <vector>

#include "/ref/ZLMediaKit/server/ShellParser.h"

namespace {

// toHex 把字节串转成小写十六进制。
std::string toHex(const std::string &s) {
    static const char *kHex = "0123456789abcdef";
    std::string out;
    for (unsigned char c : s) {
        out.push_back(kHex[c >> 4]);
        out.push_back(kHex[c & 0x0f]);
    }
    return out;
}

// S 用字面量构造 std::string，允许字面量里带 \0。
#define S(lit) std::string(lit, sizeof(lit) - 1)

// corpus 返回全部输入。
std::vector<std::string> corpus() {
    return {
        // 空白与基本切分
        S(""), S(" "), S("   \t\n  "), S("a"), S("a b c"), S("  a   b  "), S("a\tb\nc"), S("a\rb"), S("a\r\nb"),
        S("a\vb"), S("a\fb"),
        // 典型 ffmpeg 命令与参数注入
        S("/usr/bin/ffmpeg -i http://h/a.mp4 -y -f mjpeg -frames:v 1 -an /opt/media/bin/www/snap/x/1.jpeg.tmp"),
        S("/usr/bin/ffmpeg -i http://h/a.mp4 -vf scale=320:180 -y -f mjpeg -frames:v 1 -an /tmp/o.jpeg"),
        S("/usr/bin/ffmpeg -i \"http://h/a b.mp4\" -y /tmp/o.jpeg"),
        S("/usr/bin/ffmpeg -i 'http://h/a b.mp4' -y /tmp/o.jpeg"),
        S("/usr/bin/ffmpeg -i rtsp://u:p@h/live?a=1&b=2 -y /tmp/o.jpeg"),
        // 单引号
        S("'a b'"), S("a'b c'd"), S("''"), S("a''b"), S("'a\\b'"), S("'a\\nb'"), S("'a\"b'"), S("'abc"), S("a 'b"),
        // 双引号
        S("\"a b\""), S("\"a\\\"b\""), S("\"a\\\\b\""), S("\"a\\nb\""), S("\"a\\$b\""), S("\"a\\`b\""),
        S("\"a'b\""), S("\"\""), S("a\"\"b"), S("\"abc"), S("\"abc\\"), S("\"a\\qb\""), S("\"a\\tb\""),
        S("\"a\\0b\""), S("\"a\\x41b\""), S("\"a\\xzb\""),
        // 引号相邻
        S("\"a\"'b'c"), S("'a'\"b\"'c'"), S("a\"b\"c d'e'f"),
        // 反斜杠（引号外）
        S("a\\ b"), S("a\\\\b"), S("a\\nb"), S("a\\tb"), S("a\\rb"), S("a\\qb"), S("a\\'b"), S("a\\\"b"),
        S("abc\\"), S("\\"), S("a\\ "), S("\\ a"), S("a\\ \\ b"), S("\\a\\b\\f\\v"),
        S("$HOME `date` * ~ ?"), S("\\$HOME"),
        // 八进制转义
        S("\\0"), S("\\00"), S("\\012"), S("\\0123"), S("\\0777"), S("\\08"), S("\\0a"), S("\\1"), S("\\101"),
        S("a\\0b c"), S("\\0 x"),
        // 十六进制转义
        S("\\x41"), S("\\x4"), S("\\x4g"), S("\\xg"), S("\\x"), S("a\\x"), S("\\x41\\x42"), S("\\xFF"), S("\\xff"),
        S("\\x414"), S("\\x 41"), S("a\\xZZ"), S("'\\x41'"),
        // 续行（反斜杠加换行）
        S("a\\\nb"), S("'a\\\nb'"), S("\"a\\\nb\""), S("a \\\n b"), S("a\\\n"), S("\\\n"), S("a\\\n\\\nb"),
        S("a\\\r\nb"),
        // 输入里带 0 字节
        S("a\0b c"), S("a\0"), S("\0"), S("'a\0b'"),
        // Windows 风格路径（反斜杠会被当成转义）
        S("C:\\Program Files\\ffmpeg\\bin\\ffmpeg.exe -i x"), S("\"C:\\Program Files\\ffmpeg.exe\" -i x"),
        S("C:\\tmp\\new\\file.jpeg"),
        // 多字节字符
        S("\xe4\xb8\xad\xe6\x96\x87 \"\xe5\x8f\x82 \xe6\x95\xb0\""), S("a\\\xe4\xb8\xad" "b"),
        // 其他
        S("-i"), S("--"), S("a=b c=\"d e\""), S("%s -i %s -y"), S("a\tb\t\tc\n\nd"),
        // 引号里结尾处的 \x：x 被吃掉后再多读一个字符，错误位置会比输入长度大 1；\x 后面紧跟收尾引号时引号被当成普通字符
        S("\"abc\\x"), S("a \"b\\x"), S("\"a\\x\""), S("'abc\\x"), S("\"abc\\xg"),
    };
}

// parseOne 对一条输入调用上游解析器并整理成 JSON。
Json::Value parseOne(const std::string &input) {
    auto r = parse_shell_like(input);
    Json::Value e;
    e["ok"] = r.ok;
    e["error_msg_hex"] = toHex(r.ok ? std::string() : r.error_msg);
    e["error_pos"] = static_cast<Json::UInt64>(r.ok ? 0 : r.error_pos);
    Json::Value args(Json::arrayValue);
    for (auto &a : r.args) {
        args.append(toHex(a));
    }
    e["args_hex"] = args;
    return e;
}

}  // namespace

int main() {
    Json::Value root;
    root["probe"] = "process/shellparse";
    root["upstream"] = "ZLMediaKit/server/ShellParser.h";
    Json::Value cases(Json::arrayValue);
    auto inputs = corpus();
    for (size_t i = 0; i < inputs.size(); ++i) {
        Json::Value c;
        c["name"] = "s" + std::to_string(i);
        Json::Value in;
        in["text_hex"] = toHex(inputs[i]);
        c["input"] = in;
        c["expect"] = parseOne(inputs[i]);
        cases.append(c);
    }
    root["cases"] = cases;
    std::cout << root.toStyledString();
    return 0;
}
