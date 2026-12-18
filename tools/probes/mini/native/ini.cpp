/*
 * ZLM-67 INI 读写探针：调用上游 toolkit::mINI 的 parse / dump，以及 loadIniConfig 的合并逻辑。
 *
 * input：
 *   text_hex                 ini 文件全文（字节）
 *   seed                     [{key_hex,value_hex}] 合并前「全局配置」里已有的键（模拟各模块注册的默认值，
 *                            它们只在 map 里，没有注释和书写顺序）
 * expect：
 *   exception                true 表示 parse 抛了异常（loadIniConfig 会按「文件不存在」处理）
 *   values                   parse 后 map 的内容，按键的字节序，[{key_hex,value_hex}]
 *   dump_hex                 tmp.dump() 的结果（只解析不合并）
 *   unknown                  合并时「seed 里没有的新增键」，按 map 迭代顺序，[key_hex]
 *   merged_dump_hex          合并并 updateFrom 之后 ref.dump() 的结果
 *
 * 合并逻辑逐行照抄 ZLMediaKit/src/Common/config.cpp 的 loadIniConfig。
 */

#include <json/json.h>

#include <iostream>
#include <string>
#include <utility>
#include <vector>

#include "Util/mini.h"

using namespace toolkit;

namespace {

using KV = std::vector<std::pair<std::string, std::string>>;

struct Case {
    std::string name;
    std::string text;
    KV seed;
};

std::string toHex(const std::string &s) {
    static const char *kHex = "0123456789abcdef";
    std::string out;
    out.reserve(s.size() * 2);
    for (unsigned char c : s) {
        out.push_back(kHex[c >> 4]);
        out.push_back(kHex[c & 0x0f]);
    }
    return out;
}

Json::Value kvArray(const KV &kv) {
    Json::Value arr(Json::arrayValue);
    for (auto &p : kv) {
        Json::Value item;
        item["key_hex"] = toHex(p.first);
        item["value_hex"] = toHex(p.second);
        arr.append(item);
    }
    return arr;
}

// 逐字照抄 loadIniConfig 的合并过程，返回新增（未知）键。
std::vector<std::string> mergeLikeLoadIniConfig(mINI &ref, const mINI &tmp) {
    std::vector<std::string> unknown;
    for (auto &pr : tmp) {
        if (ref.find(pr.first) == ref.end()) {
            unknown.push_back(pr.first);
            ref.emplace(pr);
        } else {
            ref[pr.first] = pr.second;
        }
    }
    ref.updateFrom(tmp);
    return unknown;
}

Json::Value runCase(const Case &c) {
    Json::Value item;
    item["name"] = c.name;
    Json::Value input;
    input["text_hex"] = toHex(c.text);
    input["seed"] = kvArray(c.seed);
    item["input"] = input;

    Json::Value expect;
    try {
        mINI tmp;
        tmp.parse(c.text);
        KV values;
        for (auto &pr : tmp) {
            values.emplace_back(pr.first, static_cast<const std::string &>(pr.second));
        }
        expect["values"] = kvArray(values);
        expect["dump_hex"] = toHex(tmp.dump());

        mINI ref;
        for (auto &p : c.seed) {
            ref[p.first] = p.second;
        }
        auto unknown = mergeLikeLoadIniConfig(ref, tmp);
        Json::Value unk(Json::arrayValue);
        for (auto &k : unknown) {
            unk.append(toHex(k));
        }
        expect["unknown"] = unk;
        expect["merged_dump_hex"] = toHex(ref.dump());
        expect["exception"] = false;
    } catch (std::exception &) {
        expect["exception"] = true;
    }
    item["expect"] = expect;
    return item;
}

std::vector<Case> buildCases() {
    std::vector<Case> cs;
    auto add = [&](const std::string &name, const std::string &text, KV seed = {}) {
        cs.push_back({name, text, std::move(seed)});
    };
    const KV seedAB = {{"a.x", "1"}, {"a.y", "2"}, {"b.z", "3"}};
    const KV seedMany = {{"api.secret", "035c73f7"}, {"api.apiDebug", "1"}, {"general.flowThreshold", "1024"},
                         {"http.port", "80"}, {"http.sslport", "443"}, {"rtmp.port", "1935"}};

    // ---- 基本形状 ----
    add("basic_empty", "");
    add("basic_only_lf", "\n");
    add("basic_only_crlf", "\r\n");
    add("basic_only_spaces", "   \n\t\n");
    add("basic_one_section_lf", "[a]\nx=1\ny=2\n");
    add("basic_one_section_crlf", "[a]\r\nx=1\r\ny=2\r\n");
    add("basic_no_trailing_newline", "[a]\nx=1");
    add("basic_two_sections", "[a]\nx=1\n[b]\ny=2\n");
    add("basic_two_sections_crlf_blank", "[a]\r\nx=1\r\n\r\n[b]\r\ny=2\r\n");
    add("basic_two_sections_lf_blank", "[a]\nx=1\n\n[b]\ny=2\n");
    add("basic_mixed_eol", "[a]\r\nx=1\ny=2\r\n\n[b]\nz=3\r\n");
    add("basic_cr_only", "[a]\rx=1\ry=2\r");
    add("basic_many_blank_lf", "[a]\n\n\n\nx=1\n\n\n");
    add("basic_many_blank_crlf", "[a]\r\n\r\n\r\nx=1\r\n\r\n\r\n");

    // ---- 注释 ----
    add("comment_hash_before_key", "[a]\n# c1\nx=1\n");
    add("comment_semicolon_before_key", "[a]\n; c1\nx=1\n");
    add("comment_before_section", "# top\n[a]\nx=1\n");
    add("comment_between_sections", "[a]\nx=1\n# mid\n[b]\ny=2\n");
    add("comment_trailing_at_end", "[a]\nx=1\n# end\n");
    add("comment_crlf_blank_kept", "[a]\r\n# c\r\n\r\nx=1\r\n");
    add("comment_inline_not_stripped", "[a]\nx=1 # not a comment\n");
    add("comment_indented", "[a]\n   # indented\n\t; tab\nx=1\n");
    add("comment_multi_lines_lf", "# one\n# two\n[a]\n# three\nx=1\n");
    add("comment_only", "# only\n; only2\n");
    add("comment_utf8_chinese", "# \xe4\xb8\xad\xe6\x96\x87\xe6\xb3\xa8\xe9\x87\x8a\n[a]\n# \xe5\x80\xbc\nx=\xe4\xb8\xad\n");

    // ---- 键值 ----
    add("kv_spaces_around_equal", "[a]\n x = 1 \n");
    add("kv_tabs", "[a]\n\tx\t=\t1\t\n");
    add("kv_equal_in_value", "[a]\nx=a=b=c\n");
    add("kv_empty_value", "[a]\nx=\n");
    add("kv_empty_key", "[a]\n=v\n");
    add("kv_no_equal", "[a]\nflag\n");
    add("kv_no_equal_spaces", "[a]\n  flag  \n");
    add("kv_value_with_spaces_inside", "[a]\nx=a b  c\n");
    add("kv_key_with_dot", "[a]\nb.c=1\n");
    add("kv_key_with_brackets", "[a]\nx[0]=1\n");
    add("kv_duplicate_key_same_section", "[a]\nx=1\nx=2\n");
    add("kv_duplicate_key_with_comments", "[a]\n# c1\nx=1\n# c2\nx=2\n");
    add("kv_duplicate_three", "[a]\nx=1\ny=0\nx=2\nx=3\n");
    add("kv_case_sensitive", "[a]\nX=1\nx=2\n");
    add("kv_url_value", "[hook]\non_publish=http://127.0.0.1:80/index/hook/on_publish\n");
    add("kv_value_quotes", "[a]\nx=\"q\"\n");
    add("kv_percent_value", "[ffmpeg]\ncmd=%s -re -i %s -c:a aac -f flv %s\n");
    add("kv_utf8_value", "[a]\nname=\xe4\xb8\xad\xe6\x96\x87\n");
    add("kv_long_value", std::string("[a]\nx=") + std::string(5000, 'v') + "\n");
    add("kv_nul_in_value", std::string("[a]\nx=a") + '\0' + "b\n");
    add("kv_semicolon_value", "[a]\nx=;y\n");

    // ---- 节 ----
    add("sec_name_with_spaces", "[ a b ]\nx=1\n");
    add("sec_name_trim_inside", "[  a  ]\nx=1\n");
    add("sec_min_length_3", "[a]\nx=1\n");
    add("sec_too_short_empty", "[]\nx=1\n");
    add("sec_unclosed", "[a\nx=1\n");
    add("sec_trailing_text_after_bracket", "[a]b\nx=1\n");
    add("sec_leading_text_before_bracket", "b[a]\nx=1\n");
    add("sec_with_spaces_only_name", "[ ]\nx=1\n");
    add("sec_repeated_later", "[a]\nx=1\n[b]\ny=2\n[a]\nz=3\n");
    add("sec_repeated_with_comments", "# ca\n[a]\nx=1\n# cb\n[b]\ny=2\n# ca2\n[a]\nz=3\n");
    add("sec_empty_section_only_header", "[a]\n[b]\ny=1\n");
    add("sec_name_with_dot", "[a.b]\nx=1\n");
    add("sec_name_dot_key_dot", "[a.b]\nc.d=1\n");
    add("sec_case_sensitive", "[A]\nx=1\n[a]\nx=2\n");
    add("sec_crlf_header", "[a]\r\nx=1\r\n");

    // ---- 无节的键 ----
    add("nosec_key_first", "x=1\n[a]\ny=2\n");
    add("nosec_only_key", "x=1\n");
    add("nosec_with_comment", "# c\nx=1\n");
    add("nosec_dot_key", "a.b=1\n");
    add("nosec_after_section_reset_not", "[a]\nx=1\n[]\ny=2\n");

    // ---- 编码与字节 ----
    add("bytes_utf8_bom", "\xef\xbb\xbf[a]\nx=1\n");
    add("bytes_utf8_bom_comment", "\xef\xbb\xbf# c\n[a]\nx=1\n");
    add("bytes_gbk_comment", "# \xd6\xd0\xce\xc4\n[a]\nx=1\n");
    add("bytes_ff_at_line_end", "[a]\nx=1\xff\n");
    add("bytes_ff_at_line_start", "[a]\n\xffx=1\n");
    add("bytes_ff_inside_value", "[a]\nx=1\xff" "2\n");
    add("bytes_nul_line", std::string("[a]\n") + '\0' + "\nx=1\n");
    add("bytes_vertical_tab", "[a]\nx=1\v\n");
    add("bytes_form_feed_value", "[a]\nx=\f1\n");

    // ---- 合并 ----
    add("merge_update_existing", "[a]\nx=10\n[b]\nz=30\n", seedAB);
    add("merge_unknown_key_added", "[a]\nx=1\nnew=1\n", seedAB);
    add("merge_unknown_section", "[c]\nq=1\n", seedAB);
    add("merge_seed_only_appended_sorted", "[a]\nx=1\n", seedAB);
    add("merge_empty_file", "", seedAB);
    add("merge_comments_attached", "# ca\n[a]\n# cx\nx=1\n# cy\ny=2\n", seedAB);
    add("merge_file_order_vs_alpha", "[b]\nz=3\n[a]\ny=2\nx=1\n", seedAB);
    add("merge_dup_keys_in_file", "[a]\nx=1\nx=2\n", seedAB);
    add("merge_nosec_key", "k=1\n[a]\nx=1\n", seedAB);
    add("merge_realistic_partial", "[api]\nsecret=abc\n# p\n[http]\nport=8080\n", seedMany);
    add("merge_realistic_crlf", "[api]\r\nsecret=abc\r\n\r\n[http]\r\nport=8080\r\n", seedMany);
    add("merge_realistic_unknown_in_known_section", "[http]\nport=8080\nfoo=bar\n", seedMany);
    add("merge_seed_empty_value_key", "[a]\nx=\n", {{"a.x", "7"}, {"a.y", ""}});
    add("merge_only_comments", "# nothing\n", seedAB);
    add("merge_section_split_two_places", "[a]\nx=1\n[b]\nz=3\n[a]\ny=2\n", seedAB);
    return cs;
}

}  // namespace

int main() {
    Json::Value root;
    root["probe"] = "mini/ini";
    root["upstream"] = "ZLToolKit/src/Util/mini.h";
    Json::Value cases(Json::arrayValue);
    for (auto &c : buildCases()) {
        cases.append(runCase(c));
    }
    root["cases"] = cases;
    std::cout << root.toStyledString();
    return 0;
}
