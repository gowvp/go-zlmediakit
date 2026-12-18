/*
 * ZLM-60 状态文字探针：调用上游 HttpConst::getHttpStatusMessage。
 *
 * 用例：input {code}；expect {msg}。覆盖 -3 到 600 以及几个极端值。
 */

#include <json/json.h>

#include <climits>
#include <iostream>
#include <string>
#include <vector>

#include "Http/HttpConst.h"

using namespace mediakit;

int main() {
    Json::Value root;
    root["probe"] = "http/status";
    root["upstream"] = "ZLMediaKit/src/Http/HttpConst.cpp";
    Json::Value cases(Json::arrayValue);
    std::vector<int> codes;
    for (int i = -3; i <= 600; ++i) codes.push_back(i);
    for (int v : {601, 999, 1000, 65535, 100000, INT_MAX, INT_MIN, -100}) codes.push_back(v);
    for (int code : codes) {
        Json::Value c;
        c["name"] = "code_" + std::to_string(code);
        c["input"]["code"] = code;
        c["expect"]["msg"] = HttpConst::getHttpStatusMessage(code);
        cases.append(c);
    }
    root["cases"] = cases;
    std::cout << root.toStyledString();
    return 0;
}
