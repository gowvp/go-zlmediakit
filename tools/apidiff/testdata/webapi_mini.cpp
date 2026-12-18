// 抽取器单元测试用的缩小版 WebApi.cpp：保留上游几种注册写法，每种只留一两个例子。
// 这个文件不参与编译，只被 extract_test.go 当文本读。

static constexpr char delete_webrtc_url[] = "/index/api/delete_webrtc";
const string kConstStringPath = "/index/api/constStringPath";

// 注释里的注册不能被识别：api_regist("/index/api/inLineComment", [](API_ARGS_MAP) {});
/* 块注释里的也不行：
   api_regist("/index/api/inBlockComment", [](API_ARGS_MAP) {});
*/
static const char *kText = "api_regist(\"/index/api/inString\", [](API_ARGS_MAP) {});";
static const char *kRaw = R"x(api_regist("/index/api/inRaw", [](API_ARGS_MAP) {}); } {)x";

void installWebApi() {
    // 全套写法：检查 secret、CHECK_ARGS、各种取参方式、字符串和注释里的花括号。
    api_regist("/index/api/getThing", [](API_ARGS_MAP) {
        CHECK_SECRET();
        CHECK_ARGS("vhost", "app",
                   "stream");
        // CHECK_ARGS("commentOnly") 写在注释里，不算
        int count = allArgs["count"].as<int>();
        auto enable = allArgs["enable"].as<bool>();
        auto ratio = allArgs["ratio"].as<float>();
        auto port = allArgs["port"].as<uint16_t>();
        auto name = allArgs["name"];
        if (allArgs.hasKey("optional")) {
            val["msg"] = "花括号 { 在字符串里 } 不影响配对";
        }
        auto c = '{';
        auto big = 1'000;
    });

    // 只收 JSON，不检查 secret。
    api_regist("/index/api/jsonOnly", [](API_ARGS_JSON) {
        CHECK_ARGS("key");
        auto n = allArgs["n"].as<int>();
    });

    // 路径写成常量，处理函数是异步 string 风格。
    api_regist(delete_webrtc_url, [](API_ARGS_STRING_ASYNC) {
        CHECK_SECRET();
    });
    api_regist(kConstStringPath, [](API_ARGS_MAP_ASYNC) {
        CHECK_ARGS("id");
    });

#if defined(ENABLE_FOO)
    api_regist("/index/api/guardedFoo", [](API_ARGS_MAP) {});
#endif

#ifndef ENABLE_BAR
    api_regist("/index/api/noBar", [](API_ARGS_MAP) {});
#else
    api_regist("/index/api/hasBar", [](API_ARGS_MAP) {});
#endif

#if defined(A) && defined(B)
    api_regist("/index/api/both", [](API_ARGS_MAP) {});
#elif defined(C)
    api_regist("/index/api/onlyC", [](API_ARGS_MAP) {});
#endif//defined(C)

    // 同一路径按平台注册两次：条件用 || 连接，检查和参数取并集。
#if !defined(_WIN32)
    api_regist("/index/api/twice", [](API_ARGS_MAP) {
        CHECK_SECRET();
        CHECK_ARGS("a");
        auto x = allArgs["x"].as<int>();
    });
#else
    api_regist("/index/api/twice", [](API_ARGS_MAP) {
        CHECK_ARGS("b");
        auto y = allArgs["y"];
    });
#endif//!defined(_WIN32)

    // 不在 /index/api/ 下的根路径。
    api_regist("/index/", [](API_ARGS_MAP) {});
}
