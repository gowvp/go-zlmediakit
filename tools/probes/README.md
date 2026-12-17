# probes

用上游 C++ 源码编写的小程序，产出模块级金样，供 Go 测试与 `testdata/golden/` 对照。

## 示例

```bash
tools/builder/build.sh compile
tools/probes/run.sh tools/probes/example/native/probe.cpp
go test ./tools/probes/example/ -v
```

写法、金样流程与无 Docker 说明见 [docs/probes.md](../../docs/probes.md)。