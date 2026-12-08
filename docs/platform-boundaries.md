# 平台层与适配器边界

宿主仓库里没有任何内置适配器。微信适配器、QQ 适配器都在
`relaybot-adapters` 仓库，作为独立进程通过扩展协议接入。宿主启动后只有渠道
注册表、消息引擎、存储、媒体目录、扩展协议和管理面板；没有渠道时也能正常运行。

## 依赖方向

```text
relaybot-adapters/<platform>
  ├── 实现平台客户端、登录、扫码、事件翻译、出站执行
  ├── import github.com/wisdomLei/relaybot/sdk/channel
  ├── import github.com/wisdomLei/relaybot/sdk/channel/protocol
  └── import github.com/wisdomLei/relaybot/sdk/channel/extension

relaybot（宿主）
  ├── sdk/channel/          公开 SDK：统一模型和扩展协议类型
  ├── internal/engine     事件消费、媒体提升、持久化、分发
  ├── internal/channelhub 渠道注册表、出站校验与分发
  ├── internal/extserver  扩展协议服务端
  ├── internal/store      SQLite
  ├── internal/blobstore  媒体目录
  └── internal/web        管理面板

relaybot-plugins/<plugin>
  ├── import github.com/wisdomLei/relaybot/sdk/channel/protocol
  ├── import github.com/wisdomLei/relaybot/sdk/channel/extension
  └── 通过扩展协议注册为 kind = "plugin"
```

规则：

- 适配器和插件只依赖公开 SDK 包：`github.com/wisdomLei/relaybot/sdk/channel`、
  `github.com/wisdomLei/relaybot/sdk/channel/protocol`、`github.com/wisdomLei/relaybot/sdk/channel/extension`。
- 适配器和插件绝不 import 宿主的 `internal/...`。
- 宿主不 import 适配器或插件仓库，也不依赖它们的可执行文件。
- 宿主不负责拉起、监督或重启适配器/插件进程；由外部部署方案负责。

## 公开包

| 包 | 用途 |
|---|---|
| `github.com/wisdomLei/relaybot/sdk/channel` | 统一消息模型、能力矩阵、blob 类型、错误哨兵 |
| `github.com/wisdomLei/relaybot/sdk/channel/protocol` | 扩展协议清单、帧、wire 类型、错误映射 |
| `github.com/wisdomLei/relaybot/sdk/channel/extension` | 扩展侧客户端：注册、会话、SSE、事件、blob |

`internal/` 下的包不是公开 API，适配器和插件不应依赖。

## 平台细节的位置

- 登录、扫码、登出、Core 进程、平台媒体解析、平台重试和限流都在适配器。
- 宿主只消费 `account.status` 和 `message.created`，不主动登录、不反查平台。
- 平台原生消息 ID 只出现在适配器的 `MessageRef` 和 `RestoreData` 里；宿主不解释。
- 平台特有入站内容放 `Passthrough`；宿主只存储和展示，不参与业务判断。
- 名称、群成员、引用内容由适配器在事件里上报；宿主不提供 `contacts.resolve`。
- 所有渠道统一使用 `<channelId>/<nativeId>` 作用域；适配器只处理原生 ID。

## 扩展协议

适配器和插件共用同一套注册、session、鉴权、设置页和 blob 端点：

- 扩展进程拨宿主，宿主不拨扩展。
- 注册清单声明 `kind`、`id`、渠道/事件/能力（适配器）或触发器/事件/工具
  （插件）。
- 宿主通过 SSE 下发命令，扩展通过 HTTP 返回结果。
- 原始媒体通过宿主 blob 端点整文件上传/下载。
- 协议版本是 `relaybot.ext/v1`；不匹配直接拒绝，不降级。

v1 只有会话插件，没有进程内插件。旧插件栈（Golem SDK ABI、`pluginhost`、
`pluginabi`、`router`、`perm`、`hostcmd`、内置插件）已整体删除，不要恢复。

## 已中立化的部分

- 消息表使用 `channel_id` / `external_id` / `conversation_id`，没有平台原始
  `core_key` / `core_id` 列。
- 入站媒体通过 `channel.BlobStore` 落盘，engine 在入库前把暂存 blob 提升为
  永久 blob；适配器和插件共用同一个媒体目录。
- 宿主事件入口只有 `channel.Event`；平台原始结构留在适配器的
  `Passthrough` / `MessageRef.RestoreData` 中。
- 触发、唤醒、观察者分发、宿主服务和权限都在宿主；适配器不参与。

## 校验

```bash
# 应为空：宿主不 import 任何适配器仓库
grep -rn '"relaybot/adapters/' --include='*.go' . | grep -v '_test.go'

# 应为空：宿主不 import 旧 Golem SDK
grep -rn 'golemwx/sdk' --include='*.go' . | grep -v '_test.go'

# 应为空：适配器和插件不 import 宿主 internal
grep -rn '"github.com/wisdomLei/relaybot/internal/' --include='*.go' ../relaybot-adapters ../relaybot-plugins
```
