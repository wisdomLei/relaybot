# 平台层与适配器的边界

平台层（engine、web、hostcmd、pluginhost、store、config 等 `internal/` 包）
不 import 任何 `adapters/` 包。组装根是例外：`cmd/relaybot` 负责 new 出微信
适配器和插件运行时、把实现注入平台，并管理进程生命周期；`cmd/relaybot-devhost`
是开发机侧入口，只 import 插件运行时的开发宿主。新增或移除渠道时，只有组装根
和适配器目录需要改。

## 依赖方向

```text
adapters/wechat ──实现──▶ internal/directory.IDPolicy
                ──实现──▶ internal/channelops.Backend
                ──实现──▶ channel.Adapter
                ──持有──▶ 自己的管理页（Core 进程、登录、扫码）

adapters/golemplugin ──实现──▶ internal/pluginhost.Runtime / Client
                     ──持有──▶ Golem SDK 客户端、反向 Host 服务、开发桥
                     ──互转──▶ internal/pluginabi（平台自有 ABI 模型）

cmd/relaybot ──注入实现──▶ engine / web / supervisor / devbridge
             ──挂载管理页──▶ web.MountAdapterPage
```

登录、扫码、登出属于适配器职责。平台不提供这类接口，只消费适配器上报的
`account.status`（落在 `internal/channelstatus`），并在面板里展示状态。适配器
要提供管理界面时，自己实现 `http.Handler`，由组装根通过
`web.MountAdapterPage` 挂到已鉴权的路径下；平台只负责鉴权和入口链接。

平台定义接口，适配器实现接口，组装根连接两者。平台包不得反过来 import
`adapters/`；测试原则上不依赖真实适配器，改用局部 fake。插件进程的集成测试
是明确例外，见文末“校验”。

## 平台接口

| 接口 | 包 | 用途 | 实现 |
|---|---|---|---|
| `directory.Resolver` / `IDPolicy` | `internal/directory` | 群名解析、群 ID 规范化与校验、成员 ID 判定 | `adapters/wechat/directory.go` |
| `channelops.Backend` | `internal/channelops` | 旧插件 ABI 需要的账号、发文本/图片、引用、图片下载 | `adapters/wechat/pluginbackend.go` |
| `channel.Adapter` | `channel` | 统一的发送、会话、管理能力 | `adapters/wechat/adapter.go` |
| `web.MountAdapterPage` | `internal/web` | 挂载适配器自己的管理页 | `adapters/wechat/console.go` |
| `CoreConfig` | `adapters/wechat/config.go` | Core 可执行文件、工作目录、监听地址与就绪判断 | 适配器自己 |
| `pluginhost.Runtime` / `Client` | `internal/pluginhost` | 启动插件进程、调用能力/命令、读取描述 | `adapters/golemplugin/runtime.go` |
| 旧插件 ABI 模型 | `internal/pluginabi` | 错误类别、插件描述、命令树、能力请求/结果、调用消息 | `adapters/golemplugin/abi` 与 SDK 互转 |

`channelhub`、`channelstatus` 是渠道中立的消息与会话抽象，适配器和扩展协议
都写入它们。面板的渠道卡片只读 `channelstatus`，不询问任何适配器。

## 旧插件 ABI 的收口

`internal/` 与 `cmd/` 的非测试代码已经不再 import `github.com/golemwx/sdk`。
旧插件继续按原 ABI 运行，但边界只剩一个方向：

- `internal/pluginabi` 是平台自有的模型（错误、描述、命令树、能力、调用消息），
  engine、router、store、web、pluginhost 只依赖它。
- `adapters/golemplugin` 是唯一持有 SDK 的包：它实现
  `pluginhost.Runtime`，用 SDK 启动子进程、提供反向 Host 能力、转换描述与错误，
  并包含开发桥（`devbridge`）和开发机宿主（`devhost`）。
- `hostcap` 也移入 `adapters/golemplugin/hostcap`，发消息仍经
  `channelops.Backend` 交给渠道适配器（当前是微信 Core）。

因此“插件 ABI 自有化”剩下的是协议迁移：把插件进程从 go-plugin 换成扩展协议
的 `invoke`/`calls`，之后才能删除 `third_party/golem-sdk`。这不再是平台层的
包依赖问题。

## 仍存在的耦合

以下不是“平台 import 适配器”，但仍是微信形状的历史包袱，按优先级处理：

1. **数据列命名。** `domain.Message` 与 SQLite 的 `core_key`、`core_id`、
   `core_new_id` 仍用 “Core” 命名，语义上是“平台外部消息 ID”。重命名需要
   数据库迁移，属于独立任务。
2. **内建插件。** `plugins/archive` 直接 import `adapters/wechat/media`。
   插件不在平台层规则内，但适配器迁出仓库时这个插件也要迁出或改用平台提供
   的媒体接口。
3. **兼容性设置键。** 平台仍读取旧的 `owner_wxid` 作为 `owner_ids` 的
   回退；这是数据兼容，不是包依赖。

## 校验

```bash
# 应为空（测试除外）
grep -rn '"relaybot/adapters/' --include='*.go' internal | grep -v '_test.go'

# 应为空：平台与组装根的非测试代码不 import 旧插件 SDK
grep -rn 'golemwx/sdk' --include='*.go' internal cmd | grep -v '_test.go'

# 只有组装根可以失败
grep -rn '"relaybot/adapters/wechat' --include='*.go' . | grep -v '/adapters/wechat/'
```

测试侧有一个明确例外：`internal/pluginhost/sdk_runtime_test.go` 注入
`adapters/golemplugin/hostcap` 来跑 Windows 真实子进程的安装/回滚集成测试。
另一个进程沙箱集成测试已随运行时迁到
`adapters/golemplugin/pluginproc_runner_test.go`。测试代码不进入发布构建。
