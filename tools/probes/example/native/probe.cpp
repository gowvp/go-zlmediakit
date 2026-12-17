/*
 * 示例探针：调用 ZLToolKit 字符串工具并输出稳定 JSON，供 Go 测试读金样对照。
 */

#include <iostream>
#include <string>
#include <vector>
#include "Util/util.h"

using namespace toolkit;

// 按项目金样约定输出 JSON：键字母序、制表符缩进、末尾换行，不依赖随机或时间。
static void print_json_array(std::ostream &os, const char *key, const std::vector<std::string> &items) {
    os << "\t\"" << key << "\": [\n";
    for (size_t i = 0; i < items.size(); ++i) {
        os << "\t\t\"" << items[i] << "\"";
        if (i + 1 < items.size()) {
            os << ",";
        }
        os << "\n";
    }
    os << "\t]";
}

int main() {
    const std::string raw = "  Alpha,Beta,Gamma  ";
    std::vector<std::string> parts = split(raw, ",");

    std::string trimmed = raw;
    trim(trimmed);

    std::string lower = "HeLLo_RTSP";
    strToLower(lower);

    std::cout << "{\n";
    print_json_array(std::cout, "split_result", parts);
    std::cout << ",\n";
    std::cout << "\t\"str_to_lower_result\": \"" << lower << "\",\n";
    std::cout << "\t\"trim_result\": \"" << trimmed << "\"\n";
    std::cout << "}\n";
    return 0;
}