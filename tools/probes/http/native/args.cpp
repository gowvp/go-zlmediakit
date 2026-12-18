/*
 * ZLM-60 URL 与表单参数探针：调用上游 Parser::parseArgs 和 strCoding 的编码、解码函数。
 *
 * op 取值与用例格式：
 *   parse_args：input {str_hex, pair_delim, key_delim}；expect {pairs: [{key_hex, val_hex}]}，
 *               pairs 是 StrCaseMap 的遍历顺序（键不区分大小写排序，同键按插入顺序）。
 *   decode_component、decode_path、encode_component、encode_path：input {str_hex}；expect {out_hex}。
 */

#include <json/json.h>

#include <iostream>
#include <string>
#include <vector>

#include "Common/Parser.h"
#include "Common/strCoding.h"

using namespace mediakit;

namespace {

// 把字节串写成小写十六进制。
std::string toHex(const std::string &s) {
    static const char *kHex = "0123456789abcdef";
    std::string out;
    for (unsigned char c : s) {
        out.push_back(kHex[c >> 4]);
        out.push_back(kHex[c & 0x0f]);
    }
    return out;
}

// 语料：手写的典型写法和怪癖写法。
std::vector<std::string> curated() {
    return {
        "", "a", "a=", "=a", "=", "&", "&&", "a=1", "a=1&b=2", "a=1&a=2", "A=1&a=2", "a=1&A=2",
        "a=1&", "&a=1", "a=1&&b=2", "a&b", "a&b=", "&a&", "a=b=c", "a==", "a= b ", " a =b", "a\t=\tb",
        "a=1\r\nb=2", "a=%41", "%41=a", "a=%4", "a=%", "a=%zz", "a=%4g", "a=+", "a=x+y", "a=x%2By", "a=%2b",
        "a=%E4%B8%AD", "a=\xe4\xb8\xad", "\xe4\xb8\xad=1", "a=%00b", "a=%ff", "a=%FF", "a=%F", "a=%%41",
        "a=%25", "a=%2541", "a=%u4e2d", "secret=abc&vhost=__defaultVhost__&app=live&stream=test",
        "b=2&a=1&c=3", "Z=1&a=2&B=3&b=4", "a=1&a=2&a=3", "  ", " & ", "key=val ue", "k=v&k", "k&k=v",
        "a=1;b=2", "a:1", "a=%3D", "a=%26", "?a=1", "a=1#frag", "a=%23", "a=%3F",
        "/a/b%2Fc", "/a/%2e%2e/b", "/%E4%B8%AD%E6%96%87", "/a b", "/a+b", "/a%20b", "/a%3Fb", "/a%23b",
        "/a%2Bb", "/a%24b", "/a%26b", "/a%2Cb", "/a%3Ab", "/a%3Bb", "/a%3Db", "/a%40b", "/a%2fb", "%2F",
        "/index/api/getApiList", "/live/%7Ethis", "~tilde", "a-b_c.d!e*f'g(h)i", "$,;:@=&+", "#?",
    };
}

// 语料：按记号拼出的所有长度不超过 3 的组合，覆盖分隔符、转义、空白和多字节字符的相互作用。
std::vector<std::string> combos() {
    const std::vector<std::string> tokens = {"a", "=", "&", " ", "%41", "+", "%zz", "%", "\xe4\xb8\xad", "\t", "%2"};
    std::vector<std::string> out;
    std::vector<std::string> prev = {""};
    for (int n = 1; n <= 3; ++n) {
        std::vector<std::string> next;
        for (auto &p : prev) {
            for (auto &t : tokens) next.push_back(p + t);
        }
        out.insert(out.end(), next.begin(), next.end());
        prev = std::move(next);
    }
    return out;
}

// 记录一条编码、解码用例。
void addTransform(Json::Value &cases, const std::string &op, size_t idx, const std::string &in, const std::string &out) {
    Json::Value c;
    c["name"] = op + "_" + std::to_string(idx);
    c["op"] = op;
    c["input"]["str_hex"] = toHex(in);
    c["expect"]["out_hex"] = toHex(out);
    cases.append(c);
}

// 记录一条参数解析用例。
void addParse(Json::Value &cases, size_t idx, const std::string &in, const char *pair, const char *key) {
    Json::Value c;
    c["name"] = "parse_args_" + std::to_string(idx);
    c["op"] = "parse_args";
    c["input"]["str_hex"] = toHex(in);
    c["input"]["pair_delim"] = pair;
    c["input"]["key_delim"] = key;
    Json::Value pairs(Json::arrayValue);
    for (auto &kv : Parser::parseArgs(in, pair, key)) {
        Json::Value p;
        p["key_hex"] = toHex(kv.first);
        p["val_hex"] = toHex(kv.second);
        pairs.append(p);
    }
    c["expect"]["pairs"] = pairs;
    cases.append(c);
}

}  // namespace

int main() {
    Json::Value root;
    root["probe"] = "http/args";
    root["upstream"] = "ZLMediaKit/src/Common/Parser.cpp, ZLMediaKit/src/Common/strCoding.cpp";
    Json::Value cases(Json::arrayValue);

    auto corpus = curated();
    auto more = combos();
    corpus.insert(corpus.end(), more.begin(), more.end());
    corpus.push_back(std::string("a=\0b&c=d", 8));
    corpus.push_back(std::string(2000, 'x') + "=" + std::string(2000, 'y'));

    for (size_t i = 0; i < corpus.size(); ++i) {
        addParse(cases, i, corpus[i], "&", "=");
        addTransform(cases, "decode_component", i, corpus[i], strCoding::UrlDecodeComponent(corpus[i]));
        addTransform(cases, "decode_path", i, corpus[i], strCoding::UrlDecodePath(corpus[i]));
        addTransform(cases, "encode_component", i, corpus[i], strCoding::UrlEncodeComponent(corpus[i]));
        addTransform(cases, "encode_path", i, corpus[i], strCoding::UrlEncodePath(corpus[i]));
    }
    // 其他分隔符写法（SDP、RTSP 参数里会用）。
    const std::vector<std::pair<const char *, const char *>> delims = {{";", "="}, {"&", ":"}, {",", "="}, {"&&", "=="}, {"; ", ": "}};
    const std::vector<std::string> delimInputs = {"a=1;b=2", "a:1&b:2", "a=1,b=2", "a==1&&b==2", "a: 1; b: 2", "a=1;;b=2;", ";a=1;", "", "a"};
    for (size_t d = 0; d < delims.size(); ++d) {
        for (size_t i = 0; i < delimInputs.size(); ++i) {
            addParse(cases, 100000 + d * 100 + i, delimInputs[i], delims[d].first, delims[d].second);
        }
    }

    root["cases"] = cases;
    std::cout << root.toStyledString();
    return 0;
}
