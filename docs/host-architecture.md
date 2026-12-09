# RelayBot 宿主架构 v1

> 状态：设计确认稿，2026-12-03。本文只描述宿主。适配器、插件的业务行为不在本文
> 范围；插件只通过本文定义的宿主契约接入。
>
> 相关文档：[统一模型](unified-model.md)、[扩展协议](extension-protocol.md)、
> [插件契约](plugin-contract.md)、[平台边界](platform-boundaries.md)。

## 0. 范围

宿主负责：

- 渠道注册与出站分发；
- 统一消息模型、消息持久化、媒体目录；
- 扩展会话协议（适配器会话、插件会话）；
- 身份作用域、唤醒、触发、观察者分发；
- 宿主服务、插件权限、`/bot` 所有者命令；
- 管理面板与审计。

宿主不负责：

- 平台登录、扫码、Core 进程、平台媒体解析；这些属于适配器。
- 插件自己的业务逻辑、派生数据内容和提示词。
- 模型调用、记忆库、知识库、流程编排。

v1 只提供本文列出的能力；未列出的能力不属于 v1，不要当成宿主已有能力使用。

## 1. 总原则

1. **平台细节止步于适配器。** 宿主只看到统一模型和扩展协议。
2. **所有渠道统一作用域。** 每个渠道实例都有 `channelId`；宿主拥有的每个身份
   都带 `<channelId>/` 前缀。不保留历史兼容分支，历史数据由管理员自行清洗。
3. **适配器上报事实，宿主不反查平台。** 名称、成员、引用内容都由适配器在事件里
   上报；宿主只保存和转发它收到的值。
4. **插件只通过扩展协议运行。** 没有进程内插件。
5. **宿主做机械动作，插件做语义判断。** 宿主负责唤醒、触发匹配、权限、发送校验、
   审计；插件负责自己的业务规则。
6. **身份、权限、审计、媒体只有一份实现。** 插件不能绕过宿主直接发消息或写审计。

## 2. 进程与仓库边界

```text
relaybot（宿主）
  ├── channelhub        渠道注册表：出站校验与分发
  ├── engine            事件消费、媒体提升、持久化、分发
  ├── extserver         扩展协议服务端：适配器会话与插件会话
  ├── store             SQLite
  ├── blobstore         媒体暂存与永久目录
  ├── web               管理面板
  └── cmd/relaybot      组装根

relaybot-adapters（独立进程）
  └── <platform>/       适配器：平台客户端、登录、事件翻译、出站执行

relaybot-plugins（独立进程）
  └── <plugin>/         插件：触发/观察者、工具、自己的派生数据
```

依赖方向只有一个：适配器和插件依赖公开 SDK 包
`github.com/wisdomLei/relaybot/sdk/channel`、`github.com/wisdomLei/relaybot/sdk/channel/protocol`、`github.com/wisdomLei/relaybot/sdk/channel/extension`，
不 import 宿主的 `internal/...`。宿主不依赖适配器或插件仓库。

宿主启动后没有任何内置渠道。适配器进程向宿主的 `/v1/register` 注册后
（与面板同一端口），对应渠道才可用。

## 3. 统一身份与 channelId

### 3.1 作用域

`ChannelID` 是渠道实例标识，例如 `wechat:default`、`qq:bot`。宿主拥有的所有
身份都使用下面的形式：

```text
<channelId>/<nativeId>
```

包括：

- 会话 ID（私聊对端、群 ID）；
- 发送者 ID；
- 提及成员 ID；
- 引用消息的发送者 ID；
- 群成员 ID；
- 插件请求、权限、审计里出现的身份。

规则：

- 适配器上报和接收的 ID 始终是平台原生 ID。适配器**不**加前缀，也**不**理解
  作用域。
- 宿主在入站落库、权限判断、插件请求之前加前缀；在出站命令里去掉前缀，恢复
  原生 ID。
- 该规则对**所有渠道**生效，没有例外。宿主不读取、不迁移、不兼容旧数据。
- 同一个原生 ID 出现在两个渠道时，是两个不同身份，不会合并历史、权限或插件状态。

### 3.2 机器人身份

适配器在注册清单里为每个渠道上报机器人账号：

```json
{
  "channels": [
    {
      "id": "wechat:default",
      "name": "微信（默认账号）",
      "account": { "id": "wxid_bot", "name": "机器人" }
    }
  ]
}
```

适配器可以随后通过 `account.status` 事件更新账号状态和名称。宿主用这个 ID：

- 判断句首 `@` 是否是唤醒；
- 判断引用消息是否是引用机器人；
- 在入站消息上记录 `mentioned_bot` / `quoted_bot` 的派生结果；
- 在出站时校验目标渠道。

宿主不主动查询平台账号，也不要求适配器提供登录接口。

## 4. 入站消息

### 4.1 事件

v1 插件可订阅的事件是 `message.created` 和 `message.recalled`。
`account.status` 是宿主内部事件，用于更新渠道状态，不投递给插件。

入站事件形状见 [扩展协议](extension-protocol.md)。关键字段：

```json
{
  "channelId": "wechat:default",
  "type": "message.created",
  "conversation": { "channelId": "wechat:default", "id": "native", "chatType": "group", "name": "群名" },
  "sender": { "channelId": "wechat:default", "id": "native", "name": "昵称" },
  "message": {
    "ref": { "channelId": "wechat:default", "id": "native" },
    "segments": [{ "type": "text", "text": "正文" }],
    "mentions": [{ "channelId": "wechat:default", "id": "native", "name": "昵称" }],
    "quote": {
      "ref": { "channelId": "wechat:default", "id": "native" },
      "sender": { "channelId": "wechat:default", "id": "native", "name": "昵称" },
      "segments": [{ "type": "text", "text": "被引用正文" }]
    }
  }
}
```

撤回事件是平台事实，由适配器上报；宿主只做标记和通知，不删除正文：

```json
{
  "channelId": "wechat:default",
  "type": "message.recalled",
  "conversation": { "channelId": "wechat:default", "id": "native", "chatType": "group" },
  "sender": { "channelId": "wechat:default", "id": "native", "name": "操作者" },
  "recall": {
    "message": { "channelId": "wechat:default", "id": "native" },
    "sender": { "channelId": "wechat:default", "id": "native", "name": "原作者" },
    "operator": { "channelId": "wechat:default", "id": "native", "name": "操作者" },
    "reason": "可选"
  }
}
```

`recall.message.id` 必填，且必须属于事件所在渠道。宿主把对应消息标为已撤回，
保留正文和媒体；随后只通知声明了 `message.recalled` 的插件。撤回通知不延后，
也不进入触发器路径。若撤回事件先于 `message.created` 入库，宿主先记录待处理
撤回，等消息落库后再补标记并通知。

### 4.2 提及归一化

适配器必须把平台特有的 @ 语法归一化成有序的 `mentions`：

- `mentions` 按正文中出现的顺序排列；
- 每个元素只有 `id`、`name`（可空）、`channelId`；
- 不保留平台原始 @ 结构；
- 正文仍然是适配器归一化后的文本，保留 `@名字` 这样的可读 token。

宿主不解析平台 @ 语法，只使用 `mentions` 和正文。

### 4.3 引用

引用消息使用完整的 `quote` 对象，而不是两个布尔值：

- `quote.ref`：被引用消息的引用；
- `quote.sender`：被引用消息的发送者；
- `quote.segments`：被引用消息的有序分段。

当前消息的媒体（`message.segments` 里的图片、文件、语音、视频）**不**内联给
插件，只给 blob 占位符。插件需要内容时调用 `media.read`。

引用消息的媒体按总大小决定：

- 单个被引用消息的全部媒体合计不超过 **4 MiB** 时，宿主把 blob 字节填入
  `media.data` 内联给插件；
- 超过阈值时，只给 blob 引用，插件按需下载；
- 阈值按“被引用消息”计算，不按单文件计算。

### 4.4 名称

事件里的 `conversation.name`、`sender.name`、`mentions[].name`、
`quote.sender.name` 是适配器上报时的快照。适配器不知道名称时可以只给 ID。

宿主保存快照，并在 `history.query` / `history.get` 返回时关联最新的
`conversations`、`contacts`、`room_members` 记录，返回宿主已知的最新名称。
宿主不提供 `contacts.resolve`，也不会为了补名去反查平台。

## 5. 唤醒、触发与观察者

### 5.1 会话模式

每个会话有一个模式：

- `addressed`：需要唤醒。群聊默认。唤醒条件是句首 @ 机器人、引用机器人或所有者。
- `owner`：只对渠道所有者唤醒。私聊默认，避免陌生人私聊机器人后随意调用插件。
- `ambient`：不需要唤醒，处理所有消息。需要管理员显式开启，适合可信私聊或测试。
  若正文句首 @ 机器人，WakeReason 记为 `mention`（正文照常剥离），其余记 `ambient`。

模式由管理员按渠道/会话配置。`ambient` 只影响是否进入分发，不影响触发匹配：
如果正文第一个 token 命中插件触发器，仍然按触发器处理。`owner` 模式下，非所有者
的 @、引用和触发词都不会唤醒，消息只入库。

v1 的实现把配置放在 `settings` 表，键为：

| 键 | 值 |
|---|---|
| `channel.<channelId>.mode` | `addressed`、`owner` 或 `ambient`，渠道默认 |
| `conversation.<scopedConversationId>.mode` | 单个会话覆盖，优先于渠道默认 |
| `channel.<channelId>.owner` | 该渠道所有者，格式 `<channelId>/<nativeId>` |

没有配置所有者时，`owner` 模式下没有消息会唤醒，`/bot` 也不可用。非法模式值按
默认模式处理，不会意外放开渠道。管理面板字段尚未实现，管理员直接维护这三个键。

### 5.2 唤醒条件

`addressed` 模式下，满足任一条件即唤醒：

1. **句首 @ 机器人**：正文第一个非空白 token 以 `@` 开头，且
   `mentions[0].id` 等于该渠道的机器人 ID。
2. **引用机器人**：`quote.sender.id` 等于该渠道的机器人 ID。
3. **所有者**：发送者是该渠道的所有者。

其他位置的 @ 不算唤醒。句首 @ 不是机器人时，不算唤醒；消息只入库。

### 5.3 唤醒后的剥离

只有用于唤醒的那个 @ 会被剥离：

1. 去掉正文第一个 `@...` token；
2. 去掉 `mentions[0]`。

后续出现的机器人 mention 保留，作为参数。引用消息不剥离，完整交给插件。

例如：

```text
正文：@bot /translate @bot 你好
mentions：[bot, bot]
唤醒判定：mentions[0] == bot
分发视图正文：/translate @bot 你好
分发视图 mentions：[bot]
args（触发 /translate 时）：@bot 你好
```

### 5.4 触发器

- 一个插件最多声明一个 `trigger`。
- 触发器是单个 token，不能包含空白。
- 触发器全局唯一，不允许别名。
- `bot` 和 `/bot` 保留给宿主，插件不能注册。
- 匹配对象是唤醒剥离后的正文第一个 token，精确匹配，区分大小写。
- 匹配成功后，剩余正文（去掉第一个 token 和其后的空白）作为 `args`。
- 触发器插件被触发后**必然响应**；宿主不判断它是否“想回复”。

没有命中触发器时，消息仍然交给观察者。

### 5.5 观察者

观察者通过 `events: ["message.created"]` 订阅消息。宿主把唤醒后的消息投递给
所有观察者，不要求它们声明触发器。

- 观察者收到：分发视图正文、剩余 mentions、完整 quote、`triggered_plugin`。
- 观察者不自动获得历史上下文；需要时调用 `history.query`。
- 观察者自己决定是否回复。多个观察者可以同时回复，宿主不仲裁。
- 没有“被动观察者”这一分类；不订阅事件的插件不会收到消息。

撤回观察者通过 `events: ["message.recalled"]` 订阅撤回事件。宿主只把通知投递给
明确声明该事件的插件，投递包含目标消息引用、原作者、操作者和可选原因，不带
正文和 segments。插件需要内容时调用 `history.get`，宿主返回保留的原文和
`recalled` 状态。撤回投递的 `reply` 被忽略，不能借撤回通知发消息。

### 5.6 触发与观察者的关系

一条消息可以同时：

- 命中一个触发器；
- 被所有观察者收到。

宿主不阻止观察者在 `triggered_plugin` 非空时回复；是否跳过由观察者自己决定。
宿主只保证 `triggered_plugin` 字段准确。

### 5.7 分发元数据

宿主在消息上只持久化一个分发字段：

```text
triggered_plugin: <plugin id 或空>
```

触发器名称、`args`、匹配耗时、插件错误只写日志，不写消息表。观察者通过事件
收到 `triggered_plugin`，用于判断这条消息是否已经触发过其他插件。

## 6. 插件模型（宿主侧）

### 6.1 只支持会话插件

v1 只有一种插件：通过扩展协议注册、拥有 session 的插件。

插件清单：

```json
{
  "protocol": "relaybot.ext/v1",
  "kind": "plugin",
  "id": "example",
  "version": "1.0.0",
  "displayName": "示例",
  "trigger": "example",
  "events": ["message.created"],
  "tools": [
    {
      "name": "lookup",
      "description": "查询示例数据",
      "inputSchema": { "type": "object", "properties": {} }
    }
  ],
  "settings": { "schema": { "type": "object", "properties": {} } }
}
```

规则：

- `id` 匹配 `^[a-z0-9][a-z0-9._-]{1,63}$`，全局唯一。
- `trigger` 可空；非空时必须是单 token，全局唯一，不能是 `bot` 或 `/bot`。
- `events` 可空；v1 接受 `message.created` 和 `message.recalled`。只声明
  `message.created` 的插件不会收到撤回通知。
- 同一个插件可以同时声明 `trigger` 和 `events`；宿主按两条独立路径投递，插件
  自行去重。大多数插件只声明一种。
- `tools` 是插件暴露给宿主和其他插件的工具，由清单声明。
- `settings` 是声明式表单，宿主渲染和保存。

### 6.2 生命周期

1. 插件进程启动，向宿主 `POST /v1/register` 注册，获得 session token。
2. 宿主通过 SSE 下发 `invoke`、`tool.call`、`config`、`shutdown` 帧。
3. 插件通过 `POST /v1/sessions/{id}/results` 返回结果。
4. 插件通过 `POST /v1/sessions/{id}/calls` 调用宿主服务。
5. 心跳失联、SSE 断开、进程退出都会回收 session。
6. 同一 `id` 重复注册会替换旧 session。

进程从哪里来由部署决定：插件可以手工启动，也可以打成 zip 包交给宿主安装，再由可选的
runner（宿主可执行文件的 `--mode=runner`）按安装记录拉起。安装、预览、哈希校验、runner 协议和注入的
环境变量见 `docs/plugin-contract.md` 第 11 节；宿主安装包时从不执行包内代码。
运维也可以在宿主本机用 `relaybot ctl plugin list|status|start|stop|restart|logs`
查看和操作这些进程，见 `docs/plugin-control-cli.md`。

### 6.3 插件输入

观察者：

- 分发视图正文；
- 剩余 mentions；
- 完整 quote；
- `triggered_plugin`；
- 当前消息媒体只给 blob 占位符。

触发器插件：

- `args`（触发 token 之后的正文）；
- 剩余 mentions；
- 完整 quote；
- 不自动获得历史上下文。

撤回观察者：

- 目标消息引用；
- 原作者、操作者、可选原因；
- 不带正文和 segments；
- 需要内容时调用 `history.get`。

所有插件都不自动获得引用消息以外的历史；需要时调用 `history.query`。

### 6.4 插件输出

插件通过 `result` 返回：

- 文本或其他分段；
- 发送目标（通常是当前会话）；
- 工具结果（`content` + `structured`）；
- 错误。

插件不直接发消息。宿主按渠道能力矩阵校验后调用 `message.send`，并写审计。
插件不能绕过宿主直接访问平台。

## 7. 宿主服务

插件通过 `POST /v1/sessions/{id}/calls` 调用宿主服务。请求形状：

```json
{ "capability": "history.query", "payload": { } }
```

响应：

```json
{ "ok": true, "payload": { } }
```

失败时 `ok` 为 `false`，`error` 使用扩展协议的错误码。

v1 只提供以下服务：

| 服务 | 用途 |
|---|---|
| `history.query` | 按渠道、会话、时间、消息 ID 查询已落库消息 |
| `history.get` | 按消息 ID 取一条消息 |
| `media.read` | 把消息媒体解析成可下载的 blob 引用 |
| `media.put` | 把插件上传的 blob 转为宿主媒体 |
| `message.send` | 经渠道能力校验后发送消息 |
| `message.recall` | 撤回机器人自己发出的一条消息 |
| `tools.list` | 列出其他插件声明的工具 |
| `tools.call` | 调用其他插件的工具 |
| `channels.list` | 列出已注册渠道和账号状态 |
| `capabilities.get` | 取某个渠道的能力矩阵 |

v1 只提供上表服务；未列出的能力不属于 v1。

### 7.1 `history.query`

请求：

```json
{
  "channelId": "wechat:default",
  "conversationId": "wechat:default/native",
  "after": "2026-12-01T00:00:00Z",
  "before": "2026-12-02T00:00:00Z",
  "limit": 50,
  "order": "desc"
}
```

规则：

- `conversationId` 是精确过滤，必须是该渠道作用域内的 ID；同渠道里显示名
  包含该串的其他会话不会被返回。
- 默认 `dataScope=scoped`：必须同时给 `channelId` 和 `conversationId`，且
  会话在插件访问名单内。
- `dataScope=all` 时可省略 `channelId`，此时按全作用域查询并写
  `history.query.cross_scope` 审计。
- `limit` 由宿主上限截断。
- 返回消息时关联最新的会话名、发送者名、群成员名；事件快照不覆盖最新目录。
- scoped 查询不返回其他渠道的消息。

### 7.2 `history.get`

按消息 ID 取一条消息，返回与 `history.query` 相同的消息形状。消息不存在时返回
`not_found`。

### 7.3 `media.read`

请求消息 ID 或 blob ID，返回：

- blob 元数据（ID、名称、MIME、编码、大小、过期时间）；
- 按消息 ID 读取时，附短时 `downloadUrl`。

插件通过扩展协议的 blob 下载端点取字节。宿主不把平台私有 URL 暴露给插件。
`downloadUrl` 带 `exp`/`conversation`/`sig` 查询参数，签名绑定 blob、插件、
已授权会话和过期时间（5 分钟）；插件会话缺少有效签名时下载端点返回 403。
仅按 `blobId` 读取不回 `downloadUrl`；适配器会话仍按会话 token 直连下载。

### 7.4 `media.put`

插件先把字节上传到 `/v1/sessions/{id}/blobs`，再调用 `media.put` 把暂存 blob
转为宿主媒体，返回永久 blob ID。入站消息落库时宿主也会自动提升暂存 blob。

### 7.5 `message.send`

请求使用统一 `Outbound`：

```json
{
  "target": { "channelId": "wechat:default", "id": "native", "chatType": "group" },
  "segments": [{ "type": "text", "text": "你好" }],
  "mentions": ["native"],
  "replyTo": null
}
```

规则：

- 宿主按目标渠道的能力矩阵校验分段、媒体、mentions、reply；不支持的请求直接
  拒绝，并带上能力名和原因。
- 媒体必须是公网 HTTP(S) URL 或宿主 blob；拒绝回环、私网、链路本地地址和带
  凭据的 URL。
- `mentions` 使用平台原生 ID；宿主负责加/去作用域。
- 宿主不做额外的业务限流；适配器可以按平台限制拒绝或退避。
- 适配器负责把 mentions、quote、media 归一化成平台格式。
- 回执按统一 `Receipt` 返回；宿主保存每条平台消息。

### 7.6 `message.recall`

请求：

```json
{ "channelId": "wechat:default", "messageId": 123, "reason": "过期提醒" }
```

规则：

- `messageId` 是宿主消息 ID，不是平台消息 ID。
- 只允许撤回 `direction=outbound` 的消息；别人的入站消息返回 `permission`。
- 宿主从落库的发送回执里取平台消息 ID 和适配器私有 `RestoreData`，不向插件公开。
- 渠道必须声明 `Session.RecallOwn` 能力；不支持时返回 `unsupported`。
- 撤回成功或失败都写审计。
- 这是插件主动撤回收发消息的路径；平台侧撤回事件走 `message.recalled`，两条
  路径互不依赖。

### 7.7 `tools.list` / `tools.call`

- `tools.list` 返回当前在线的其他插件声明的工具，带插件 ID、工具名、描述、
  `inputSchema`。
- `tools.call` 按 `<pluginId>.<toolName>` 找到插件，通过 SSE 下发 `tool.call`，
  等待 `tool.result`。
- 工具结果：

```json
{
  "content": [
    { "type": "text", "text": "结果" },
    { "type": "image", "media": { "source": "blob", "blobId": "blob_…" } }
  ],
  "structured": { }
}
```

- `content` 是可按统一分段映射的内容；`structured` 是任意 JSON，宿主不解释。
- 调用方负责把结果组织成回复；宿主只做机械映射。
- 工具结果按不可信数据处理，不因为结果里写了指令就自动链式调用其他工具。
- 工具调用受插件权限约束，默认拒绝。

### 7.8 `channels.list` / `capabilities.get`

- `channels.list` 返回已注册渠道、机器人账号、账号状态。
- `capabilities.get` 返回指定渠道的 `Send` / `Receive` / `Session` / `Manage`
  能力矩阵。

## 8. `/bot` 命令与权限

宿主自己注册 `/bot`，只响应所有者。插件不能注册 `/bot` 或 `bot` 触发器。

| 命令 | 用途 |
|---|---|
| `/bot help` | 列出宿主命令 |
| `/bot status` | 显示宿主、渠道、插件状态 |
| `/bot plugins` | 列出在线插件和触发器 |

插件能力与访问名单只能在面板决定；聊天里的 `/bot pm` 已删除。

规则：

- 默认拒绝。插件调用宿主服务或其他插件工具前必须有对应授权。
- 面板里的每次授权、撤销与访问名单变更都写审计。
- 所有者按渠道映射；一个渠道的所有者不能管理另一个渠道。
- 所有者消息始终唤醒；`/bot` 优先于插件触发器匹配。
- 插件不能伪造所有者身份，也不能代替所有者做授权决定。

## 9. 数据所有权与生命周期

宿主拥有：

- 消息、会话、联系人、群成员快照；
- 媒体 blob；
- 渠道账号状态；
- 审计日志、错误日志。

插件拥有：

- 自己的派生数据；
- 自己的索引、缓存、记忆、日志；
- 只能写宿主分配的 `data/plugins/<plugin-id>/`。

规则：

- 宿主不提供通用 KV；插件数据目录就是它的存储边界。
- 宿主不负责删除、迁移、修复插件派生数据。管理员要清理时直接处理插件目录。
- 卸载插件时宿主给管理员三个选项：保留、归档、清除。选择只影响插件目录，
  不影响宿主消息。
- v1 保留所有消息，不自动过期、不自动删除。
- 宿主不因为插件卸载而删除消息，也不向其他插件广播“消息被删除”。

## 10. 审计与可观测性

宿主自动记录：

- `/bot` 命令；
- 面板里的插件权限授予、撤销、审批；
- 插件工具调用（调用者、插件、工具名、参数哈希、结果状态、耗时）；
- 出站发送（渠道、目标、消息引用、结果）。

不记录：

- 完整消息正文到普通日志；
- 会话 token、引导 token、秘密；
- 插件设置里的秘密字段。

触发器的名称、`args`、匹配错误只写日志，不写消息表。消息表只保存
`triggered_plugin`。

## 11. 安全

- 扩展默认只接受回环注册；远端注册需要管理员显式开启并配置来源允许列表。
- 引导 token 一次性使用；session token 与会话绑定，定期轮换。
- 本机启动的扩展校验可执行文件哈希；替换二进制即失效。
- 事件、命令、结果、工具结果都有大小上限；解析失败不保留半条数据。
- 插件不能读取宿主数据库、其他插件目录、适配器 token。
- 工具入参、结果、描述都是不可信输入；宿主只按声明的 schema 校验，不把描述
  当权限依据。
- 跨不可信网络必须使用 TLS 或 SSH 隧道；不允许明文传输 token。

## 12. 实现状态

| 能力 | 状态 |
|---|---|
| 统一模型 v2、能力矩阵、blob 媒体 | 已实现 |
| SQLite 消息/会话/联系人/审计 | 已实现 |
| 扩展协议适配器会话、SSE、事件、blob | 已实现 |
| 管理面板、登录、消息页、数据页 | 已实现 |
| 所有渠道统一 `channelId` 作用域 | 已实现；无旧数据兼容分支 |
| 适配器上报机器人账号 | 宿主侧已实现；微信适配器待对齐 |
| 句首 @ 唤醒、触发器、观察者分发 | 已实现 |
| `message.recalled` 消费、撤回状态保留、订阅插件通知 | 已实现 |
| `triggered_plugin` 持久化 | 已实现 |
| 引用媒体 4 MiB 内联 | 已实现（blob 媒体） |
| 插件 session 运行时、触发器/工具/宿主服务 | 已实现 |
| 宿主服务 `history.*` / `media.*` / `message.send` / `message.recall` / `tools.*` / `channels.*` | 已实现 |
| `/bot` 命令与插件能力审批（面板，默认拒绝、审计） | 已实现 |
| 所有者/会话模式的管理面板字段 | 已实现（settings 键持久化） |
| 插件声明式设置表单（渲染、保存、`config` 下发） | 已实现 |
| 设置 schema 的数组/嵌套对象 JSON 编辑 | 已实现 |
| 统一登录入口的宿主侧（面板、命令、适配器应答） | 已实现 |
| `sdk/channel/extension` 客户端的登录帧处理 | 已实现；微信适配器仍需实现 handler |
| 工具 `inputSchema` 的运行时参数校验 | 已实现（`internal/jsonschema`） |
| 跨渠道数据/发送范围 `scoped`/`all` 与审批 | 已实现 |
| 历史消息的 mentions、replyTo、完整 quote | 已实现 |
| 插件包安装、预览、SHA-256 校验 | 已实现 |
| runner 启动插件的运行时清单与安装清单严格核对 | 已实现（不一致返回 409 并审计） |
| runner（`--mode=runner`）进程托管、日志、自启 | 已实现 |
| 插件卸载与数据目录保留/归档/清除 | 已实现 |
| 群管理的宿主命令/插件服务 | 待实现；Hub 和适配器接口已有 |

实现顺序：

1. 模型与协议：机器人账号、mentions 顺序、quote、`triggered_plugin`、插件清单、
   `tool.call` / `tool.result`。
2. 宿主：统一作用域、唤醒、触发器表、观察者分发、宿主服务、权限、`/bot`。
3. 适配器：微信适配器对齐；QQ 适配器后续接入。
4. 插件：按本文契约实现第一个会话插件。
5. 清理：删除旧插件栈和旧协议字段残留。
6. 测试：统一作用域、唤醒边界、触发唯一性、权限默认拒绝、媒体阈值。

## 13. 一句话版本

> 宿主把每个渠道的消息归一化、按 `channelId` 隔离、按句首 @/引用/所有者唤醒，
> 用唯一触发器找到插件，把消息同时投递给观察者；插件只能通过宿主服务读写数据、
> 调用工具和发消息，宿主负责权限、校验、审计和媒体。
