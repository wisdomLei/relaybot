# RelayBot 插件契约（宿主侧 v1）

> 状态：宿主侧运行时已实现（2026-12-03）；插件自身仍需在独立仓库实现。本文是
> 宿主与插件之间的契约。插件自己的业务逻辑、提示词、数据内容不在本文范围。
>
> 相关文档：[宿主架构](host-architecture.md)、[扩展协议](extension-protocol.md)、
> [统一模型](unified-model.md)。

## 0. 范围

v1 只有一种插件：**会话插件**。它通过扩展协议注册，拥有 session 生命周期，
可以声明触发器、订阅 `message.created` / `message.recalled`、暴露工具、使用宿主服务。

v1 只定义会话插件；未列出的插件形态和宿主服务不属于 v1。插件不能直接发消息、
直接访问平台、直接写宿主数据库或审计。所有对外动作都经过宿主服务和能力校验。

## 1. 注册

插件进程启动后调用 `POST /v1/register`：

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
  "settings": { "schema": { "type": "object", "properties": {} } },
  "pages": [
    { "id": "board", "title": "看板", "icon": "board", "url": "http://127.0.0.1:7902/board" }
  ]
}
```

规则：

- `id` 匹配 `^[a-z0-9][a-z0-9._-]{1,63}$`，全局唯一。
- `version` 必填。
- `trigger` 可空；非空时是单个 token，全局唯一，不能包含空白，不能是 `bot`
  或 `/bot`。一个插件最多一个触发器，没有别名。
- `events` 可空；v1 接受 `message.created` 和 `message.recalled`。声明后就是
  观察者；只声明 `message.created` 的插件不会收到撤回通知。
- 同一个插件可以同时声明 `trigger` 和 `events`；宿主按两条独立路径投递，插件
  自行去重。
- `tools` 是插件暴露的工具，由清单声明。工具名在插件内唯一，对外名称是
  `<pluginId>.<toolName>`。
- `settings` 是声明式 JSON Schema 表单，宿主渲染和保存；插件不能注入 HTML/JS。
- `pages` 是插件自己的回环页面列表，由宿主在插件卡片上展示；只有插件可以声明，
  适配器声明会在注册时被拒。字段和更新方式见第 12 节。
- 唤醒和触发由宿主统一处理，插件只声明 `trigger` 和 `events`。

## 2. 触发器插件

触发器插件声明一个 `trigger`。

宿主：

1. 先判断消息是否唤醒；
2. 如果唤醒来源是句首的 `@机器人`，从分发视图正文里剥离这一个 token，
   同时去掉对应的 `Mentions[0]`；其它唤醒方式（引用、私聊主人等）不改正文；
3. 取分发视图正文的第一个 token，精确匹配触发器；
4. 命中后把**去掉触发词后的剩余正文**作为 `args`，连同剩余 mentions、完整
   quote 投递给插件。

规则：

- 触发器被命中后，插件**必然响应**。宿主不判断插件是否想回复。
- 触发器匹配精确、区分大小写。
- 触发器不能是插件 ID 的别名集合；一个插件只有一个名字。
- 未命中触发器的消息仍然交给观察者。
- **分发视图正文不因命中触发器而改变。** `ctx.body`（清单里的 `Invocation.Body`）
  仍是第 2 步之后的正文，包含触发词本身；只有 `ctx.trigger` / `ctx.args` 反映
  触发器命中。需要"去掉触发词"的正文请用 `args`，不要从 `body` 自己截取。
  观察者拿到的也是同一份正文（同样只做过第 2 步的 `@机器人` 剥离），只是
  `ctx.trigger` / `ctx.args` 为空。
- 触发器插件不自动获得历史上下文；需要时调用 `history.query`。

输入：

```json
{
  "args": "剩余正文",
  "mentions": [ { "channelId": "wechat:default", "id": "native", "name": "昵称" } ],
  "quote": {
    "ref": { "channelId": "wechat:default", "id": "native" },
    "sender": { "channelId": "wechat:default", "id": "native", "name": "昵称" },
    "segments": [ { "type": "text", "text": "被引用正文" } ]
  }
}
```

## 3. 观察者插件

观察者插件声明 `events: ["message.created"]`。

宿主把唤醒后的消息投递给所有观察者：

- 分发视图正文（与触发器插件收到的 `ctx.body` 相同；消息同时命中触发器时，
  正文里仍保留触发词）；
- 剩余 mentions；
- 完整 quote；
- `triggered_plugin`（空表示没有命中触发器）；
- 观察者的 `ctx.trigger` / `ctx.args` 为空，即使这条消息命中了某个触发器；
- 当前消息媒体只给 blob 占位符。

规则：

- 观察者自己决定是否回复；宿主不要求响应。
- 多个观察者可以同时回复，宿主不仲裁。
- 观察者可以在 `triggered_plugin` 非空时跳过，也可以继续处理；这是插件自己的
  策略。
- 观察者不自动获得历史上下文；需要时调用 `history.query`。
- 没有“被动观察者”分类；不订阅 `message.created` 就不会收到消息。

### 3.1 撤回观察者

订阅 `message.recalled` 的插件会收到通知型投递：

```json
{
  "kind": "recall",
  "channelId": "wechat:default",
  "conversation": { "channelId": "wechat:default", "id": "wechat:default/123", "chatType": "group" },
  "message": { "channelId": "wechat:default", "id": "native" },
  "messageId": 42,
  "sender": { "channelId": "wechat:default", "id": "wechat:default/wxid_author" },
  "recall": {
    "message": { "channelId": "wechat:default", "id": "native" },
    "sender": { "channelId": "wechat:default", "id": "wechat:default/wxid_author" },
    "operator": { "channelId": "wechat:default", "id": "wechat:default/wxid_operator" },
    "reason": "…"
  }
}
```

规则：

- 召回投递没有正文和 segments；插件需要内容时调用 `history.get`，返回里带
  `recalled=true` 和原始正文。
- 宿主忽略召回投递的 `reply`，通知型事件不能顺带发消息。
- 访问白名单/黑名单与 `message.created` 相同。
- 只有声明了 `message.recalled` 的插件才会收到；未订阅的插件没有额外开销。
- 如果撤回事件先于消息入库，宿主会先记录状态，等消息落库后再通知。

## 4. 输出

插件通过 `POST /v1/sessions/{id}/results` 返回结果。

普通回复：

```json
{
  "v": 1,
  "type": "result",
  "id": "cmd_…",
  "ok": true,
  "payload": {
    "segments": [ { "type": "text", "text": "回复内容" } ],
    "target": { "channelId": "wechat:default", "id": "native", "chatType": "group" }
  }
}
```

工具结果：

```json
{
  "v": 1,
  "type": "tool.result",
  "id": "call_…",
  "ok": true,
  "payload": {
    "content": [ { "type": "text", "text": "结果" } ],
    "structured": { }
  }
}
```

规则：

- 插件不直接发消息；宿主校验渠道能力后发送。
- `content` 是按统一分段可映射的内容；`structured` 是任意 JSON，宿主不解释。
- 插件返回的分段、媒体、mentions 仍然要经过宿主能力校验。
- 错误使用扩展协议错误码：`unsupported`、`permission`、`not_found`、
  `expired`、`rate_limited`、`unavailable`、`outcome_unknown`、`internal`。

## 5. 宿主服务

插件调用：

```json
POST /v1/sessions/{id}/calls
{ "capability": "history.query", "payload": { } }
```

响应：

```json
{ "ok": true, "payload": { } }
```

失败：

```json
{ "ok": false, "error": { "code": "permission", "message": "…" } }
```

v1 白名单：

| 服务 | 用途 |
|---|---|
| `history.query` | 查询本渠道的历史消息 |
| `history.get` | 按消息 ID 取一条消息 |
| `media.read` | 把消息媒体解析成可下载的 blob 引用 |
| `media.put` | 把插件上传的 blob 转为宿主媒体 |
| `message.send` | 经渠道能力校验后发送消息 |
| `message.recall` | 撤回机器人自己发出的一条消息 |
| `tools.list` | 列出其他插件的工具 |
| `tools.call` | 调用其他插件的工具 |
| `channels.list` | 列出渠道和机器人账号状态 |
| `capabilities.get` | 取渠道能力矩阵 |

v1 只提供上表服务；未列出的能力不属于 v1。

`tools.call` 的 `name` 是 `<插件 ID>.<工具名>`。插件 ID 和工具名都允许包含点，
宿主按“在线且声明了该工具的最长插件 ID”解析全名，而不是在第一个点处切分：
`tool.box.lookup` 指向插件 `tool.box` 的工具 `lookup`。两个插件名都能拼出同一
全名时（`a` 的 `b.c` 与 `a.b` 的 `c`），以实际声明了该工具的插件为准。

### 5.1 历史

`history.query` 返回本渠道（或已获全量数据权限时的任意渠道）消息，排序固定为
`(timestamp, 宿主行 id)`，`limit` 由宿主上限截断。返回时关联宿主已知的最新
发送者名；会话名随 `conversationName` 一并返回。

请求字段（全部可选）：

```json
{
  "channelId": "wechat:default",
  "conversationId": "wechat:default/123",
  "messageId": 42,
  "query": "关键词",
  "after": "2026-12-01T00:00:00Z",
  "before": "2026-12-02T00:00:00Z",
  "limit": 100,
  "order": "desc",
  "cursor": { "timestamp": "2026-12-09T00:00:03.12Z", "messageId": 88123 },
  "types": ["text", "image"],
  "senderIds": ["wxid_alice", "wechat:default/wxid_bob"],
  "excludeRecalled": false,
  "excludeSystem": false
}
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `channelId` | 空 | scoped 权限下必填；`dataScope=all` 时可省略 |
| `conversationId` | 空 | 精确匹配存储的会话身份；scoped 权限下必填 |
| `messageId` | 0 | 直查模式：只按宿主行 id 返回一条，忽略其他过滤和新参数，响应不含 `hasMore`/`nextCursor` |
| `after` / `before` | 空 | RFC3339，含端点 |
| `order` | `desc` | `desc` 或 `asc` |
| `limit` | 100 | `<=0` 取 100；`>2000` 截到 2000。旧版的「>200 重置为 100」已改为截断，200–2000 按请求返回 |
| `cursor` | 空 | 上一页的 `nextCursor` 原样回传；`timestamp` 和 `messageId` 必须同时给或同时不给，只给一个返回参数错误 |
| `query` | 空 | body 或 ai_text 的字面子串，见下 |
| `types` | 空 | 精确匹配 `message_type`，数组内 OR；空数组不过滤；最多 32 项 |
| `senderIds` | 空 | 精确匹配存储的 sender id，数组内 OR；空数组不过滤；最多 64 项 |
| `excludeRecalled` | false | true 时排除 `recalled=1` |
| `excludeSystem` | false | true 时排除 `message_type='system'` |

`query` 语义：

- 两端空白去除；空串不过滤；超过 128 个字符（按 rune 计）返回参数错误。
- 匹配 `body` 或 `ai_text` 的**字面子串**，不做分词、不支持通配符；`%`、`_`、
  `\` 都按普通字符处理。
- 长度 ≥3 个字符时走 trigram 全文索引；1–2 个字符走 LIKE 范围扫描。两条路径
  结果一致，只是短查询更慢，建议始终带 `conversationId` 和时间窗。
- ASCII 大小写不敏感（FTS 索引和 LIKE 都折叠 ASCII 大小写）；中文没有大小写。
- 不提供相关度排序，结果仍按 `(timestamp, id)` 排序。
- 与旧版相比是超集：旧版只匹配 `body`，现在 `ai_text` 也能命中（例如图片、
  语音的可读描述）。旧调用只会多命中，不会少命中。

`types` 的已知值：`text`、`image`、`file`、`voice`、`video`、`mixed`、`notice`、
`system`。适配器自定义段类型按字面值匹配；未知值不报错，只是可能查不到。

`senderIds` 接受两种写法：带渠道前缀的存储 id（`wechat:default/wxid_alice`，
也就是消息里 `sender.id` 的值），或裸 id（`wxid_alice`，宿主在 `channelId`
非空时补成 `channelId + "/" + id`）。已经是「渠道前缀」形式的 id 原样使用。
这里默认按**精确值**比较，不复用面板搜索框「id 或名字模糊匹配」的语义。

`excludeSystem` 映射为 `message_type <> 'system'`，只排除宿主的中性系统事件；
`notice`（群公告类）不算系统消息。微信 type 51（已读/同步）在适配器入库前就被
丢弃，宿主库里不存在，因此不需要也不会处理原始 51。

第一期不提供 `direction` 过滤；消息里的 `direction` 字段仍然返回。

分页：`cursor` 只负责定位，`after`/`before` 只限定范围，两者可以同时使用。
keyset 严格按 `(timestamp, id)` 比较，同时间戳不丢不重。翻页期间才写入、且
时间戳早于游标的消息会被跳过；需要完整窗口时请用闭合的 `after`/`before`。

响应：

```json
{
  "messages": [ "…" ],
  "hasMore": true,
  "nextCursor": { "timestamp": "2026-12-09T00:00:03.12Z", "messageId": 88123 }
}
```

- `hasMore`：是否还有下一页。列表模式总会返回，`messageId` 直查模式不返回。
- `nextCursor`：本页最后一条的位置（`asc` 和 `desc` 都用最后一条）；仅在
  `hasMore=true` 时返回，未返回时省略。
- 页大小还有 3.5 MiB（序列化后）的软预算：逐条累加序列化结果，超预算就截断并
  置 `hasMore=true`；单条超预算时仍返回这一条。正常文本页到不了这个量级。
- 旧宿主没有 `hasMore` 字段时，插件应按 `false` 处理；旧插件忽略新增字段即可。

每条消息包含 `conversationName`、`mentions`、`replyTo` 和完整 `quote`
（`ref` / `sender` / `segments` / `text`）。`mentions` 的 ID 和 `quote` 内的
ID 都是宿主作用域 ID；引用媒体只给 blob/url 引用，不内联字节。每条消息的字段
与 1.2.x 完全一致，没有 compact 或删减。

每条消息还带 `externalId`：平台侧消息 id（例如微信 msgid）。`messageId` 仍是
宿主行 id，两者不能混用；宿主没有平台 id 时省略该字段。

默认数据权限是 `scoped`：必须同时给 `channelId` 和 `conversationId`，且会话
在插件访问名单内；`dataScope=all` 才可省略 `channelId`，见 5.5。

`history.get` 的消息不存在时返回 `not_found`。

被平台撤回的消息不会删除正文，返回里增加：

```json
{ "recalled": true, "recalledAt": "…", "recalledBy": "wechat:default/wxid_operator", "recallReason": "…" }
```

插件自行决定是否把已撤回内容用于业务；宿主不在模型提示词层做过滤。

### 5.2 媒体

`media.read` 按 `(channelId, messageId)` 返回该消息引用的 blob 元数据（含
`encoding`）和短时 `downloadUrl`；URL 携带 `exp`/`conversation`/`sig`，签名
绑定 blob、插件、已授权会话和过期时间，当前有效期为 5 分钟。插件用会话 token
请求该 URL 取字节；缺少签名、签名不符或已过期时宿主返回 403。仅按 `blobId`
读取时只返回元数据，不返回 `downloadUrl`。`media.put` 接收插件已上传的暂存
blob，返回永久 blob ID。

`blobs[]` 的 `origin` 标明来源：`message` 表示消息正文的媒体，`quote` 表示
引用（含按引用回填）的媒体。正文与引用重复同一 blob 时只出现一次，并按正文
记为 `message`。裸 `blobId` 查询和 `media.put` 不返回 `origin`。

当前消息的媒体只给占位符；引用消息的媒体合计不超过 4 MiB（v1 固定，不可配置）
时内联，超过时只给 blob 引用。

### 5.3 发送

`message.send` 使用统一 `Outbound`。宿主按渠道能力矩阵校验：

- 分段类型、媒体来源、大小、时长；
- mentions 和 reply 的约束；
- 公网 URL（拒绝回环、私网、链路本地、带凭据的地址）；
- blob 是否存在、是否过期。

宿主不做额外业务限流；适配器可以按平台限制拒绝。适配器负责把 mentions、
quote、media 归一化成平台格式。

发送是 at-most-once：失败时 `message.send` 返回错误（wire `code` 与可读
`message`），宿主不落行、不排队、不补偿重发，重启后也不补发。重复可见性由
插件自己负责——需要重试就在插件内重试，并依赖平台或适配器的幂等键。完整语义
见 `docs/extension-protocol.md` §6「出站投递（at-most-once）」。

### 5.4 撤回

`message.recall` 只接受 `{ "channelId", "messageId" }`，其中 `messageId` 是宿主消息
ID。宿主只允许撤回 outbound 消息，并从发送回执中取平台消息 ID 和适配器私有
`RestoreData`；插件看不到这些数据。渠道不支持 `Session.RecallOwn` 时返回
`unsupported`。撤回成功或失败都写审计。

### 5.5 数据与发送范围

插件的 `access` 声明两个宿主服务范围：

```json
{
  "access": {
    "mode": "blacklist",
    "dataScope": "all",
    "sendScope": "scoped"
  }
}
```

- `mode` 只控制哪些会话能唤醒插件（投递）；
- `dataScope` 控制 `history.*`、`media.read` 能读哪些会话；
- `sendScope` 控制 `message.send`、`message.recall` 能操作哪些会话；
- 取值 `scoped`（默认）或 `all`；声明 `all` 只是申请，管理员批准后才生效；
- 待审批期间全量查询返回 `permission`，会话内查询仍可用；
- 被拒绝同样返回 `permission`，不会静默降级为空结果。

`scoped` 仍按插件访问名单判断，与投递名单一致：黑名单模式下名单内的会话被排除，
白名单模式下只有名单内的会话可用。

## 6. 工具

插件在清单里声明工具：

```json
{
  "name": "lookup",
  "description": "查询示例数据",
  "inputSchema": {
    "type": "object",
    "properties": { "query": { "type": "string" } },
    "required": ["query"]
  }
}
```

宿主通过 SSE 下发 `tool.call`：

```json
{ "v": 1, "type": "tool.call", "id": "call_…",
  "payload": { "name": "lookup", "arguments": { "query": "…" } } }
```

规则：

- 宿主注册时校验 `inputSchema` 是合法 JSON。`tool.call` 到达后、投递给插件前，
  宿主先按 `inputSchema` 校验 `arguments`；不通过的直接以 `invalid`（错误码
  `invalid_args`）拒绝，不投递给插件。支持的关键字见 6.1。
- schema 校验只保证参数形状。插件仍必须自己执行业务校验（状态、权限、外部
  约束、schema 之外的语义），并且不能把 schema 当权限依据。
- 工具结果按不可信数据处理；不因为结果里有指令就自动调用其他工具。
- 工具调用默认拒绝，必须有宿主服务授权（见第 7 节）。
- 工具结果有大小上限；超限截断或拒绝，不把超大内容塞进宿主状态。
- 工具不能绕过宿主直接发消息或访问平台。

### 6.1 设置与 JSON Schema 校验

插件在注册清单里用 `settings.schema` 声明设置表单，宿主渲染并保存；插件不能
注入 HTML/JS。工具参数的运行时校验和面板保存设置时的校验使用同一个内置校验器
（`internal/jsonschema`），它是 v1 的稳定行为：只接受下列关键字子集，未知关键字
被忽略，`$ref` 和远程 schema 不解析。

支持的关键字：`type`、`enum`、`const`、`required`、`properties`、
`additionalProperties`、`items`、`minLength`、`maxLength`、`minimum`、`maximum`、
`pattern`、`minItems`、`maxItems`、`minProperties`、`maxProperties`、`allOf`、
`anyOf`、`oneOf`、`not`。

以下写法同属契约，按 JSON Schema 语义处理：布尔 schema（`true` 接受任意值，
`false` 拒绝任意值）、`type` 取字符串数组（任一匹配即通过）、
`additionalProperties` 取 schema 对象（逐个校验未在 `properties` 里声明的字段）。
其他位置出现的关键字、以及 `$ref` 等本表之外的写法一律忽略。

面板保存设置时，除 schema 校验外还有固定的结构上限（不依赖插件自己声明）：

| 限制 | 值 |
|---|---|
| 保存后的设置文档总大小 | 256 KiB |
| 嵌套深度 | 8 层 |
| 单个数组长度 | 100 项 |

超出上限或 schema 不匹配会拒绝保存并给出原因，不会悄悄裁剪。这些上限和关键字
集合是 v1 契约的一部分；放宽或收紧都需要变更单。

**秘密字段。** 判定是精确匹配、区分大小写，来源只有两个：

- 属性 schema 里 `"secret": true`；
- 或 `"format": "password"`（v1 唯一的 format 别名）。

其他 `format` 值（例如 `"email"`）不改变秘密语义。秘密语义只作用于 schema
顶层 `properties` 里的字段：面板只显示空输入框，不回显已存值；提交空字符串
表示保留原值，"清除"按钮或提交 `null` 才会删除。嵌套对象整体以 JSON 编辑器
保存，其中声明的 `secret` 不生效，作者不要把秘密放进嵌套对象。秘密值仍会通过
`config` 下发给插件（插件需要用它），但不会出现在面板、审计详情（只记字段名）
或日志里。

### 6.2 跨插件工具调用

插件通过宿主服务 `tools.call` 调用其他插件的工具。名称必须是
`<calleePlugin>.<tool>`；调用自己没有意义，会被直接拒绝。

```json
{ "name": "other-plugin.lookup", "arguments": { }, "via": "page:board" }
```

- **默认拒绝。** 除了调用方要有 `tools.call` 服务授权，目标插件所在卡片还必须由
  管理员显式授权「允许其他插件调用」。授权粒度是 `(调用方插件, 目标插件, 工具名)`；
  缺少这一行就拒绝，并写 `tool.call` 审计（`status=denied reason=no-grant`）。
- 面板上的「整个插件」授权只展开为**当前**已声明的工具。目标插件以后新增的工具
  默认仍未授权，需要管理员再授权一次；撤销「整个插件」会删除该调用方到目标插件
  的全部工具授权，立即生效。
- 授权只决定“能不能调”；目标插件自己的会话白名单/黑名单、工具参数 schema、
  宿主服务权限照常生效。授权与撤销写 `plugin.tool.*` 审计。
- 每个 `(调用方, 目标插件)` 每分钟最多 120 次调用，超出返回 `rate_limited`，
  写 `status=denied reason=rate-limited` 审计。
- 结果体上限 1 MiB。超限时保留能放下的文本内容、丢弃 `structured`，在响应里标
  `truncated: true`，并写 `tool.result.truncated` 审计；不会把超大结果塞回宿主。
- 成功路径写 `status=granted result=ok|error via=<调用方自述>` 审计。`via` 是调用方
  自己填写的来源说明（例如 `page:board`），只作为线索记录，不能当作鉴权依据。
- 宿主配置 `RELAYBOT_CROSS_PLUGIN_DENY=0` 可以临时关闭默认拒绝，回到旧的“有
  `tools.call` 授权即可调用任意插件工具”行为；授权数据保留，重新开启后立即恢复
  生效。这是灰度回滚开关，不是默认状态。

## 7. 权限

默认拒绝。插件在调用宿主服务或其他插件工具前，必须获得对应授权。

模型是"注册时申请，管理员决定"：插件在注册清单里用 `permissions` 声明它需要的
宿主服务，管理员在面板的授权弹窗里逐项决定，之后可以在插件卡片里随时改。

```json
{ "permissions": ["history.query", "message.send"] }
```

- `permissions` 只接受宿主已知的 10 项服务名（`protocol.HostServices`）；出现未知
  名字注册直接被拒。不填或空数组表示不申请任何宿主服务。
- 只要有未决定的申请项，插件就处于"待授权"：会话已建立，但不投递任何消息（触发器
  和观察者都拦），宿主服务调用全部拒绝。
- 首次注册按清单逐项写入待决定行；重新注册时新增的项标为待决定，消失的项删除，
  已有项的决定保留——插件升级不会重置管理员的选择。
- 待授权是插件级的，不按渠道隔离；宿主服务和会话白名单/黑名单是两个独立维度，
  两者都通过才投递。
- 所有授权、撤销写审计（`plugin.permissions.*`）。
- 触发器被命中不等于获得宿主服务权限；插件仍然需要显式授权。
- 授权只能在面板里决定。聊天里的 `/bot pm` 已删除，渠道主人不能用聊天命令授权。
- 「允许其他插件调用」不写在清单里，只能由目标插件的管理员在卡片上按调用方授权；
  它和清单里的 `tools.call` 服务授权是两个独立开关，见 6.2。

## 8. 数据

插件只能写宿主分配的目录：

```text
data/plugins/<plugin-id>/
```

规则：

- 宿主不提供通用 KV；插件数据目录就是存储边界。
- 插件自己管理索引、缓存、记忆和日志的内容与格式。
- 宿主不删除、不迁移、不修复插件派生数据。
- 卸载插件时管理员必须选一种数据处置，只影响该插件的宿主记录、包目录和数据目录，
  不影响宿主消息、会话、联系人和审计：
  - `keep`：保留 `data/plugins/<id>/`，只删除安装记录和包目录；
  - `archive`：把数据目录移动到 `data/plugin-archive/<id>-<时间戳>/`，再删除安装
    记录和包目录；
  - `delete`：删除数据目录、安装记录和包目录，不可恢复。
- 卸载前宿主先让在线插件退出；如果它在宽限期内没有退出，卸载中止，不删除仍在
  运行进程下面的数据。
- 宿主消息不自动过期，也不因为插件卸载而删除。

## 9. 生命周期

1. 注册，获得 `sessionId` 和短期 token。
2. 建立 SSE 命令流。
3. 按心跳周期上报；失联超过 3 个周期回收 session。
4. 接收 `invoke`、`tool.call`、`config`、`shutdown`。
5. 通过 `/results` 返回结果，通过 `/calls` 调用宿主服务。
6. 正常退出时 `DELETE /v1/sessions/{id}`；异常退出由宿主回收。

同一个 `id` 重复注册会替换旧 session。宿主回收后，该插件的触发器和工具立即从
在线列表移除。

## 10. 安全

- 插件不能读取宿主数据库、其他插件目录、适配器 token。
- 插件设置里的秘密字段只写不读回：面板不回显，审计只记字段名，日志不记录值；
  具体约定见 6.1。
- 事件、命令、结果、工具结果都有大小上限。
- 跨不可信网络必须使用 TLS 或 SSH 隧道。
- 插件进程默认由外部监督；宿主也可以选配 runner（宿主可执行文件的 `--mode=runner`）托管已安装的
  插件包，见第 11 节。宿主自身从不直接拉起插件进程。
- 插件崩溃或持续失败时，宿主移除其触发器和工具，并在面板显示原因。

## 11. 插件包与托管进程

插件可以作为一个 zip 包交给宿主安装。安装只读文件、校验清单并解包，**从不执行**
包内代码；是否启动、何时启动由管理员在面板决定。

### 11.1 包格式

插件包有两种运行时：

- `process`（默认）：包内自带可执行文件，由 runner 作为子进程拉起；
- `script`：包内是 JavaScript 入口，由 runner 内的 goja 沙箱执行，不产生子进程。

```text
# 进程插件
plugin.zip
├── plugin.json        # 安装清单（必需）
├── bin/...            # 可执行文件，plugin.json 的 entry 指向这里
└── assets/...         # 插件自带资源，原样解包

# 脚本插件
plugin.zip
├── plugin.json        # 安装清单（必需）
├── plugin.js          # entry 指向的 JS 入口
└── assets/...         # 插件自带资源，原样解包
```

`plugin.json` 字段：

| 字段 | 说明 |
|---|---|
| `id` | 插件 ID，`^[a-z0-9][a-z0-9._-]{1,63}$` |
| `version` | 语义化版本，必须是 `major.minor.patch`，可带 `-prerelease` 和 `+build`（如 `1.2.3`、`1.2.3-rc.1`、`1.2.3+build.5`）；非 semver 的包在安装时被拒绝 |
| `displayName` | 面板显示名，可省略 |
| `runtime` | `process` 或 `script`；省略时按 `process`，旧包不受影响 |
| `engine` | 脚本插件必填，目前只支持 `js`；进程插件必须省略 |
| `entry` | 相对路径：进程插件指向可执行文件，脚本插件指向 JS 入口（如 `plugin.js`） |
| `args` | 启动参数数组，仅进程插件使用，可省略 |
| `env` | 额外环境变量对象，仅进程插件使用，可省略 |
| `autostart` | 宿主启动时是否自动拉起；只对 runner 托管的本机安装包生效，外部自行启动的进程不受它影响 |
| `limits` | 脚本插件沙箱配额，可省略；见下 |
| `permissions` | 脚本插件沙箱权限，可省略；见下 |
| `manifest` | 完整的扩展协议清单（`id` / `version` 必须与包一致） |

脚本插件的 `limits`（零值表示用引擎默认值，负数被拒绝）：

| 字段 | 默认 | 上限 | 说明 |
|---|---|---|---|
| `timeoutMs` | 10000 | 30000 | 单次调用和顶层的执行超时；超过上限的包在安装时被拒绝，不做静默截断 |
| `memoryMb` | — | — | v1 接受该字段但不生效：只校验为非负，不做内存限制 |
| `maxResponseBytes` | 1 MiB | 8 MiB | 单次返回结果的字节上限 |

脚本插件的 `permissions` 与 `manifest.permissions`（宿主服务授权）是两套：
这里管沙箱能力，`manifest.permissions` 管插件能调用哪些宿主服务。

| 字段 | 说明 |
|---|---|
| `network` | 出站域名白名单。每项是主机名或 `host:port`，精确匹配；拒绝协议、路径、凭据和通配符。空数组表示不允许联网 |
| `storage` | 是否开放插件的私有键值存储（`ctx.storage`），并套用存储配额 |

校验：

- `version` 必须是 semver（见上表）；`manifest.id` 和 `manifest.version` 必须与
  `plugin.json` 一致；
- 清单按 `sdk/channel/protocol` 的规则校验（权限、事件、工具、设置 schema 等）；
- `runtime=script` 必须声明 `engine`，`runtime=process` 不得声明 `engine`；
  `limits` 不得为负，`network` 逐项校验；
- 拒绝绝对路径、`..` 穿越、Windows 盘符、符号链接和超限条目；
- 包 SHA-256 和 entry 文件 SHA-256 在安装时记录；启动前重新校验 entry 哈希，
  变化则拒绝启动（脚本插件的 entry 是 JS 文件，规则相同）。

### 11.1.1 脚本 API

脚本入口运行在宿主注入的全局对象 `relaybot` 上：

| 成员 | 值 | 说明 |
|---|---|---|
| `relaybot.engine` | `"js"` | 沙箱引擎名 |
| `relaybot.version` | `"js"` | 弃用别名，与 `engine` 同值，下个里程碑移除 |
| `relaybot.onMessage` / `onRecall` / `onTool` / `onConfig` | 函数 | 宿主调用的处理入口 |

`relaybot.version` 从来不是语义化版本号。需要判断运行时请读 `relaybot.engine`；
真正的 API 版本号以后由 `relaybot.apiVersion` 提供（本轮不提供）。

**脚本侧错误码。** `ctx.*` 调用失败时抛出的 JS 错误对象（`name` 为 `GoError`）
除 `message` 外还带稳定的 `code`；脚本按 `code` 分支，不要匹配 `message` 文本。
`code` 是固定集合，新增类别必须走契约变更单：

| `err.code` | 含义 |
|---|---|
| `permission_denied` | 宿主服务未授权，或插件没有对应沙箱权限 |
| `quota_exceeded` | 配额或大小上限：storage 配额、请求/响应/返回体超限、宿主限流 |
| `timeout` | 调用或网络请求超时 |
| `network_blocked` | 出站被沙箱网络策略拒绝：不在白名单、私网/回环地址、非 https、重定向过多 |
| `invalid_args` | 参数缺失或类型不对；也包括宿主按 `inputSchema` 拒绝的工具参数 |
| `internal` | 宿主内部错误或未分类错误；按 `message` 记录，不要依赖具体文本 |

```js
try {
  ctx.reply("hi");
} catch (e) {
  ctx.log("warn", "reply failed: " + e.code + ": " + e.message);
}
```

`message` 不重复类别前缀（例如权限错误只有一个 `channel permission denied: …`）。
单次调用超时由沙箱中断执行，不能通过 `try/catch` 捕获；宿主记录超时并重建 VM。

上限：包 256 MiB、单文件 64 MiB、解包总量 512 MiB、条目 4096 个、
`plugin.json` 256 KiB。私有存储配额为 256 KiB（整个 `storage.json`，按 JSON
编码后计），v1 固定，不随插件声明变化。

上面这些数字、以及脚本超时、HTTP 超时与重定向、设置文档上限等，由
`relaybot limits --json` 机器可读导出（见 11.5），插件作者和 SDK 以导出为准。

解包位置：`data/packages/plugins/<id>/<version>/`。安装记录写入宿主数据库，
与在线 session 无关；离线安装记录会单独出现在面板里。

### 11.2 面板接口

- `POST /plugins/install/preview`：`multipart/form-data`，文件字段 `package`。
  只读 `plugin.json` 并计算哈希，返回 JSON：
  `id`、`version`、`displayName`、`entry`、`permissions`、`events`、`tools`、
  `settingsSchema`、`accessMode`、`dataScope`、`sendScope`、`packageSize`、
  `packageHash`、`uploadToken`、`expiresAt`。脚本插件额外返回 `runtime`、
  `engine`、`limits`、`runtimePermissions`；进程插件不返回这四个字段。
  `uploadToken` 15 分钟内有效，只可用于一次安装。
- `POST /plugins/install`：`multipart/form-data` 文件字段 `package`，或普通表单
  字段 `uploadToken`（预览返回）。解包并写安装记录，不启动进程。
- `POST /plugins/{id}/start|stop|restart`：委托给 runner。
- `GET /plugins/{id}/logs?tail=200`：返回 runner 落盘的纯文本日志。
- `POST /api/plugins/{id}/tools/{name}/invoke`：管理员 JSON 入口，在没有聊天
  消息的情况下调用插件工具（排障与 E2E）。见 §11.2.1。
- `GET /plugins/{id}/p/{pageId}`：插件卡片上的「打开」链接。页面可用时 302 跳到
  插件声明的回环 URL 并写 `plugin.page.open` 审计；不可用时 303 回
  `/plugins?err=插件页面不可用`。宿主只做重定向，不嵌入、不代理、不注入令牌，
  见第 12 节。

启动按钮在 runner 未配置时置灰；包和离线安装记录仍然保留。

#### 11.2.1 管理员工具调用

`POST /api/plugins/{id}/tools/{name}/invoke` 是插件工具对外调用的另一条授权
路径：调用者是管理员会话，不是聊天里的用户，也不是另一个插件。

- 鉴权与其它面板 POST 相同（会话 cookie、同源检查、CSRF 令牌）。CSRF 令牌
  可放在表单字段 `csrf`，也可放在 `X-CSRF-Token` 头；JSON 端点用头，请求体
  保持单一 JSON 文档。
- 请求体：`{"arguments": {...}}`，`application/json`，上限 1 MiB；空体等于
  无参数，是否接受由工具的 `inputSchema` 决定。
- 插件与工具名从路径分别取得，不再按 `<plugin>.<tool>` 重新切分，因此带点
  的工具名或插件 id 不会被误解析。
- 超时 30 秒，由端点自带；不沿用 2 分钟的派发 TTL。响应上限 1 MiB。
- 成功：`{"ok":true,"result":{"content":[...],"structured":...}}`，与
  `tools.call` 的 `ToolResult` 相同。
- 失败：`{"ok":false,"error":{"code":"...","message":"..."}}`。

| code | HTTP | 含义 |
|---|---|---|
| `invalid_request` | 400 | 请求体不是 JSON、超过 1 MiB，或缺少插件/工具名 |
| `plugin_not_found` | 404 | 宿主没有这个插件（无安装记录，本进程也从未注册过） |
| `plugin_offline` | 503 | 插件已知但当前不在线（包括调用过程中掉线） |
| `tool_not_found` | 404 | 插件在线，但没有声明这个工具 |
| `invalid_args` | 400 | 参数不符合工具的 `inputSchema` |
| `timeout` | 504 | 30 秒内没有返回 |
| `plugin_error` | 502 | 工具执行失败、结果超过 1 MiB，或会话错误 |

审计沿用现有 `tool.call`：`actor` 为 `admin:<管理员账号>`，`subject` 为
`<plugin>.<tool>`，`detail` 只记 `ok`/`error code=...` 与工具 schema；参数值
从不写入审计。管理员入口不改变插件自己的权限判断：插件能调用哪些宿主服务、
能访问哪些会话，仍由 §6 与访问名单决定。

**这两套 code 不是同一套。** 上表是管理员 API 层自己的错误码，只描述「这次
调用为什么没成功」；脚本里看到的 `err.code`（§11.1.1，`permission_denied`、
`quota_exceeded`、`timeout`、`network_blocked`、`invalid_args`、`internal`）
是脚本沙箱给插件的分类。二者同名不代表同义，`plugin_error` 也不能当作
`err.code` 使用。对应关系：

| 插件侧情况 | 管理员端点呈现 |
|---|---|
| 工具抛错、脚本 `err.code` 为 `internal` / `permission_denied` / `quota_exceeded` / `network_blocked` | `plugin_error` 502（错误文本里带有插件自己的说明，但没有稳定的脚本 code 字段） |
| 脚本 `err.code` 为 `timeout`，或运行超过 30 秒 | `timeout` 504 |
| 管理员端点返回 `invalid_args` 400 | 宿主的 `inputSchema` 校验未通过，不是脚本抛出的 `invalid_args` |
| 工具不存在、插件离线、插件未知 | 分别是 `tool_not_found`、`plugin_offline`、`plugin_not_found`，脚本侧没有对应 code |

需要按脚本分类分支的调用方，应在插件内部处理并返回结构化结果；管理员端点只
保证上表这七种码。

### 11.3 runner

runner 是宿主可执行文件的 `--mode=runner` 模式，不再单独分发二进制；它通过回环
HTTP 控制进程。进程插件由它拉起子进程；脚本插件在它的 goja 沙箱里执行，
不产生子进程。它不感知权限、设置或审计，这些都在宿主。

| 环境变量 | 说明 |
|---|---|
| `RELAYBOT_RUNNER_LISTEN` | 监听地址，默认 `127.0.0.1:8791`；必须是回环地址 |
| `RELAYBOT_RUNNER_TOKEN` | 必需，Bearer 令牌 |
| `RELAYBOT_PACKAGE_ROOT` | 包根目录，默认 `data/packages`；插件在 `plugins/` 下，适配器在 `adapters/` 下 |
| `RELAYBOT_PLUGIN_PACKAGES_DIR` | 旧变量，仍兼容；旧值指向 `.../plugins` 时自动取其父目录 |
| `RELAYBOT_RUNNER_LOG_DIR` | 日志目录，默认 `logs/plugins` |

宿主侧两个变量指向同一个 runner：

| 环境变量 | 说明 |
|---|---|
| `RELAYBOT_PLUGIN_RUNNER_URL` | runner 回环地址，例如 `http://127.0.0.1:8791` |
| `RELAYBOT_PLUGIN_RUNNER_TOKEN` | 与 runner 的 `RELAYBOT_RUNNER_TOKEN` 相同 |

runner 启动插件时在插件环境里注入：

- `RELAYBOT_HOST_URL`：宿主扩展协议入口；
- `RELAYBOT_PLUGIN_ID`：插件 ID；
- `RELAYBOT_BOOTSTRAP_TOKEN`：短期、单次注册令牌，只在该插件第一次注册时有效。

停止时先发 `shutdown` 帧，超时后终止整个进程树；日志按插件落盘并轮转。
插件的命令流（SSE）结束时，宿主立即注销该 session，不再等待 45 秒心跳超时，
因此面板上的在线状态会在进程退出后马上变为离线。

Windows 上 runner 拉起的每个子进程都在同一个 Job Object 里
（`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`）。runner 正常退出、崩溃或被硬杀时，系统会连带
结束适配器/插件，以及它们自己再拉起的孙进程（例如适配器的平台 core）；桌面壳再把
runner 本身放进自己的 Job，所以 shell 退出同样会收掉整棵树。Job 不可用时回退为
`taskkill /T /F`。非 Windows 行为不变。

启动子进程前 runner 会做防双开检查：安装记录里的入口和 `private` 可执行文件、同一包目录
下同名的可执行文件（旧版本目录残留）都算旧实例，先整树清理再启动；清理不掉就拒绝启动。
包可以在 `env` 里声明 `RELAYBOT_GUARD_PORTS`（逗号或空格分隔的固定端口），宿主把它转成
启动守卫并在启动子进程前从环境里移除；端口仍被占用时 runner 拒绝启动并写日志，避免两个
实例同号互踢。该守卫只在 Windows 生效。

### 11.3.1 注册时的清单核对

用 runner 启动令牌注册的插件，宿主会把运行时清单与安装记录里的 `manifest`
逐项比对：`protocol`、`kind`、`id`、`version`、`displayName`、`trigger`、
`permissions`、`events`、`keywords`、`wakeWords`、`tools`、`settings`、
`access`、`channels`、`commands`、`services`、`pages`。权限、事件等列表按集合比较，
声明顺序不影响结果；对象键顺序和 raw JSON 的空白也不影响结果。`pages` 在两侧
都把缺失规范化为空列表，所以“安装包含 pages、运行时清单暂未声明”同样会被判为
差异；插件升级后要两边一致。

任何差异都会让注册返回 409，并写 `plugin.manifest.reject` 审计（actor 为
`plugin-runner`），插件进程随后自行退出。这样替换二进制后无法悄悄扩大权限、
增加工具或改动设置 schema。用长期 bootstrap token 注册的外部进程不做这项
核对，只保留版本冲突提示。

### 11.4 安装状态字段

面板把安装记录合并进在线插件卡片：

| 字段 | 含义 |
|---|---|
| `installed` | 存在安装记录 |
| `managed` | 由 runner 托管（在线且已安装） |
| `installedVersion` | 安装记录里的版本 |
| `autostart` | 安装清单要求开机自启 |
| `canStart` | runner 可用、可发起启动 |
| `installConflict` | 外部进程的在线版本与安装版本不一致（runner 启动的插件在注册时就会被严格拒绝） |

未在线的安装记录通过独立的 `PluginInstalls` 列表展示（`id`、`displayName`、
`version`、`runtime`、`engine`、`autostart`、`canStart`、`installedAt`）。
在线卡片的 `runtime` / `engine` 取自安装记录：脚本插件显示“脚本 · JS”，
原生进程或外部进程显示“原生进程”。

### 11.5 limits 导出（`relaybot limits --json`）

宿主二进制带一个只读子命令，导出本版本实际执行的数值上限，供插件 SDK 与作者
工具做机器 diff，不再手抄：

```text
relaybot limits --json
{
  "hostCommit": "756ef63582a93d51f0cb3c173a853b1187b9a69d",
  "entries": [
    { "id": "package.maxBytes", "value": 268435456, "unit": "bytes",
      "origin": "host", "stability": "stable",
      "source": "github.com/wisdomLei/relaybot/internal/hostlimits: PackageMaxBytes",
      "appliesTo": "plugin zip size at preview and install" }
  ]
}
```

- `hostCommit` 是构建时写入的 VCS 提交；构建不带 VCS 信息时（例如 `go run` 或
  从源码包构建）为空字符串。
- `entries` 覆盖所有由宿主 Go 常量决定的条目，`id` 与 SDK `limits.json` 一致。
  仅由契约决定、宿主不计算的条目（如 `invocation.memoryMb.enforced`）不在
  此列。`origin` 恒为 `host`；`stability` 为 `stable` 或 `internal`，后者表示
  实现细节、作者不应依赖。
- 值与宿主执行代码引用同一批常量（`internal/hostlimits`）。宿主测试锁定
  `id` 集合与数值，增删改必须同时改契约并走变更单。
- 不带 `--json` 时输出 ID / 值 / 单位三列的表格，方便人工查看。

### 11.6 规范导出（`relaybot spec --json`）

标识符与触发词规则同样由宿主导出，SDK 生成 JSON Schema 时直接嵌入，不再手抄：

```text
relaybot spec --json
{
  "hostCommit": "…",
  "patterns": {
    "pluginId": "^[a-z0-9][a-z0-9._-]{1,63}$",
    "toolName": "^[a-z0-9][a-z0-9._-]{0,63}$",
    "semver":   "^…$"
  },
  "trigger": {
    "reserved": ["bot", "/bot"],
    "rule": "single token: no whitespace by Go's Unicode whitespace rules, and not one of the reserved tokens",
    "match": "after trimming leading whitespace, the first whitespace-delimited token … is ctx.args"
  }
}
```

- 三条正则与宿主校验（`sdk/channel/protocol`、`internal/pluginpkg`）引用同一常量，
  SDK schema 可直接嵌入 `patterns` 的值。
- 触发词不是正则：宿主用 Go 的 Unicode 空白判定，而 RE2 的 `\s` 只覆盖 ASCII。
  因此导出为 `rule` + `reserved` + `match`；schema 若用 `^\S+$` 近似，需知道
  这个边界差异。

## 12. 插件页面（pages v1）

插件可以声明最多 8 个页面，由插件进程自己在本机回环地址上提供。宿主只在插件
卡片上展示页面标题、图标和地址，并在管理员点击时跳转；宿主不嵌入、不代理、
不抓取页面内容。

`services[]` 这一版保持不变：字段、语义和展示位置都不改。`pages` 是唯一的
新增页面机制，两者各自显示，互不覆盖。

### 12.1 清单字段

```json
"pages": [
  { "id": "board", "title": "看板", "icon": "board", "url": "http://127.0.0.1:7902/board" }
]
```

| 字段 | 规则 |
|---|---|
| `id` | 必填，插件内唯一，匹配 `^[a-z0-9][a-z0-9_-]{0,31}$` |
| `title` | 必填，1–40 个字符（按 Unicode 码点计） |
| `icon` | 可选，≤32 个字符；宿主只当作文本展示，不下载图标资源 |
| `url` | 可选，≤2048 字节；为空表示页面已声明但当前不提供 |

- 每个插件最多 8 个页面；超过、重复 `id`、`id`/`title` 为空或超出长度都让整次
  注册或整次更新失败。
- `url` 为空是合法的：页面仍然出现在卡片上，但宿主把它当作不可用，不提供打开
  链接。非空时只接受 `http` / `https`，主机必须是回环地址：`127.0.0.1`、
  `localhost` 或 `::1`；端口必须是 1–65535。不接受用户信息（`user:pass@`）、
  控制字符和超过 2048 字节的地址。
- 回环别名按同一目标处理（例如 `localhost` 与 `127.0.0.1`、默认端口省略）。
- 页面地址不能指向宿主自己的面板监听地址（监听地址、配置里的监听地址或
  `PublicBaseURL`）。命中的页面在注册和更新时都会被拒，避免把宿主面板伪装成
  插件页面。
- 路径、查询串和片段原样保留；宿主不重写 URL。
- 页面对象只接受这四个字段，出现未知字段会让整次请求失败。清单其它部分仍按
  原有宽松规则解析，避免旧清单因为宿主新增字段而无法注册。
- 只有插件可以声明 `pages`；适配器声明会在注册时返回 400。

### 12.2 注册与能力协商

注册成功响应新增可选的 `features` 数组。宿主启用 pages 时，插件会收到：

```json
{ "features": ["pages.v1"] }
```

- 没有 `pages.v1` 表示宿主不支持或已关闭页面功能；插件不应调用更新接口。
- 宿主关闭 pages 时：带 `pages` 的注册返回 400，注册响应不带 feature，
  `POST /v1/pages` 返回 404。
- 旧插件不读 `features` 也能正常注册；不声明 `pages` 的插件行为完全不变。

### 12.3 运行时更新：`POST /v1/pages`

页面列表可以在会话内随时整表替换。请求没有 session id 路径参数，身份只由
Bearer 会话令牌反查：

```http
POST /v1/pages
Authorization: Bearer <session-token>
Content-Type: application/json

{ "pages": [ { "id": "board", "title": "看板", "url": "http://127.0.0.1:7902/board" } ] }
```

成功返回 200 和宿主实际接受的列表：

```json
{ "pages": [ { "id": "board", "title": "看板", "url": "http://127.0.0.1:7902/board" } ] }
```

规则：

- **整表替换。** 每次调用都用请求里的列表替换该插件的全部页面；`{"pages":[]}`
  清空。多次调用不合并，以最后一次成功调用为准。
- 请求体是单个 JSON 文档，顶层只接受 `pages`，页面对象规则同 12.1；未知字段
  直接 400。
- 校验是全有或全无：任一条不合法，整批都不写入，返回 400：

  ```json
  { "error": "invalid_pages",
    "rejected": [ { "index": 0, "id": "Bad ID", "reason": "..." } ] }
  ```

  `index` 是请求数组下标，`id` 是原样回显（可能为空），`reason` 是可读原因。
- 会话令牌无效或已过期返回 401，**不写库**，也不改动已有页面。
- 适配器会话调用返回 403；只有插件能更新页面。
- 限频按反查出来的插件计，与连接数无关：每个插件每小时最多 30 次更新。超限
  返回 429，带 `Retry-After: 60`，本次不写入。
- 宿主页面功能未就绪或已关闭时返回 404 / 503；插件应按“不支持”处理，不要重试
  到成功为止。
- 页面更新本身不写审计；管理员打开页面时写 `plugin.page.open`（subject 为插件
  id，detail 只记 `page=<pageId>`），不记录 URL。

可用性生命周期：

- 注册成功时用清单里的 `pages` 替换该插件的页面表，并标记为可用。
- 插件停止、断线或 session 被回收后，页面标记为不可用；重新注册或再次成功
  调用 `POST /v1/pages` 后恢复。
- 卸载插件时删除页面记录。
- 宿主重启时所有页面先标记为不可用，等插件重新注册或重新推送后恢复。

### 12.4 SDK

`sdk/channel/extension` 的会话对象提供：

- `Session.Features()`：注册响应里的能力列表副本；
- `Session.HasFeature(protocol.FeaturePagesV1)`：是否支持页面；
- `Session.UpdatePages(ctx, pages)`：调用 `POST /v1/pages` 并返回宿主接受的列表。

`UpdatePages` 在未协商到 `pages.v1` 时直接返回 `ErrPagesUnsupported`，不发请求。
HTTP 结果映射为可区分的哨兵错误：

| 情况 | 错误 |
|---|---|
| 宿主不支持 / 已关闭（无 feature、404/405/501） | `ErrPagesUnsupported` |
| 会话无效（401） | `ErrPagesUnauthorized` |
| 限频（429） | `ErrPagesRateLimited` |
| 校验失败（400） | `ErrPagesInvalid`，并可用 `errors.As` 取出 `PagesRejectedError.Rejected` |

### 12.5 面板与安全

- 插件卡片新增「页面」区域，逐条显示标题、图标和完整 URL；可用时「打开」链接
  带 `target="_blank"` 和 `rel="noopener noreferrer"`，不可用时置灰。
- 打开链接走 `GET /plugins/{pluginId}/p/{pageId}`：可用时 302 跳到存储的 URL，
  并写 `plugin.page.open` 审计；插件离线、页面未注册、URL 为空或指向宿主面板
  时 303 回 `/plugins` 并提示「插件页面不可用」。
- **回环地址不是授权。** 宿主只把管理员浏览器导向插件自己声明的地址；页面由
  插件进程提供，宿主不校验其内容，也不向页面注入管理员身份或令牌。页面如果
  需要鉴权，由插件自己决定，并且不能假设访问者一定来自面板。
- 页面不能借此读取宿主数据库、其他插件目录或适配器令牌；它仍然只是插件进程
  暴露的一个普通 HTTP 页面，受插件自身权限边界约束。

## 13. 实现状态

| 能力 | 状态 |
|---|---|
| 扩展协议注册、session、SSE、结果、blob | 已实现 |
| 插件清单的 trigger / events / tools 校验 | 已实现 |
| 触发器匹配、观察者分发、`triggered_plugin` | 已实现 |
| `invoke` 分发视图与 `payload.reply` | 已实现 |
| 宿主服务 `/calls` | 已实现 |
| `tool.call` / `tool.result` | 已实现 |
| 宿主服务授权（清单 `permissions`、注册弹窗、卡片内撤销） | 已实现 |
| 插件会话白名单/黑名单 | 已实现 |
| 插件数据目录分配 `data/plugins/<id>/` | 已实现 |
| 插件声明式设置表单与 `config` 下发 | 已实现 |
| 设置 schema 的数组/嵌套对象 JSON 编辑提交 | 已实现 |
| 插件包安装、预览、哈希校验 | 已实现 |
| runner 启动插件的运行时清单与安装清单严格核对 | 已实现 |
| runner（`--mode=runner`）进程托管与日志 | 已实现 |
| 插件卸载（保留/归档/清除数据目录） | 已实现 |
| `history.query/get` 的 @ 关系与完整引用 | 已实现 |
| 插件页面（清单 `pages`、`POST /v1/pages`、卡片跳转） | 已实现 |
| 跨插件 `tools.call` 默认拒绝、面板授权、限频与结果截断 | 已实现 |
| limits / 标识符规范导出（`relaybot limits --json`、`relaybot spec --json`） | 已实现 |

实现顺序见 `docs/host-architecture.md` 第 12 节。
