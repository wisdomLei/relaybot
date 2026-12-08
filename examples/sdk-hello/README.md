# sdk-hello

这是一个独立 module（`example.com/sdk-hello`），演示第三方只依赖公开 SDK
就能编译并运行：它只 import `sdk/channel` 与 `sdk/channel/protocol`，
不连宿主、不读环境变量，也没有 `replace`。

SDK 版本来自公开 tag `sdk/v0.1.0`（见 `go.mod` 的 `require`）。

运行方式：

```sh
go run .
```
