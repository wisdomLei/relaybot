# RelayBot 扩展协议（v1）

> 状态：宿主服务端与扩展客户端骨架已实现。`internal/extserver` 提供注册、
> SSE 命令流、事件/结果/心跳和 blob 中转；`sdk/channel/extension` 提供扩展侧
> 客户端。协议仍处于 v1 冻结前阶段，字段变更按本文的版本规则处理。
>
> 目标是把适配器和插件从宿主仓库里解耦出去：第三方在自己的仓库里实现、
> 独立发版，宿主运行时加载，不需要重编译或重启。
>
> 本文只定义 HTTP + SSE + JSON 协议和注册清单。部署、域名、反向代理、服务
> 编排都不属于本协议。
>
> 统一模型里的能力矩阵、分段、媒体来源、透传和账户状态见
> `docs/unified-model.md`；宿主的唤醒、触发、观察者和宿主服务见
> `docs/host-architecture.md`；插件侧契约见 `docs/plugin-contract.md`。
>
> v1 只有一种插件：通过本协议注册的会话插件。

## 1. 设计原则

- **连接方向固定：扩展进程拨宿主，宿主不拨扩展。** 这样适配器/插件不需要
  公网入口，NAT 后、开发机、同机子进程走同一套机制。
- **JSON 是唯一协议载体。** 注册清单也是 JSON，不引入 YAML 解析器；YAML
  只可能作为人工编辑的等价写法，不进协议。
- **版本协商前置。** 握手时双方声明协议版本，宿主只接受自己支持的版本。
- **能力先声明，后校验。** 清单里的能力矩阵是契约；宿主在出站前用矩阵校验，
  不适配的请求直接拒绝，不把“能不能发图”留给运行时试错。
- **扩展不进入管理面板同源。** v1 只支持声明式表单；自定义页面必须隔源。

## 2. 角色与拓扑

```text
┌──────────────┐   POST /v1/register（一次性引导令牌）
│ 适配器进程    │ ───────────────────────────────▶ ┐
│ (第三方仓库)  │   GET  /v1/sessions/{id}/commands │
│              │ ◀─────────────────────────────── │   宿主（本仓库）
│              │   POST /v1/sessions/{id}/events   │
│              │   POST /v1/sessions/{id}/results  │
└──────────────┘                                   ┘
```

一个扩展进程可以承载多个渠道实例（例如两个微信账号），也可以只承载一个。
会话插件复用同一套注册与会话机制，帧类型和宿主路由见第 7 节。

## 3. 注册

`POST /v1/register`，请求头 `Authorization: Bearer <bootstrap-token>`。

插件还接受由宿主签发的**插件启动令牌**：runner（宿主可执行文件的 `--mode=runner`）启动已安装插件时
注入 `RELAYBOT_BOOTSTRAP_TOKEN`，该令牌短期有效、绑定插件 `id`、只能成功注册一次。
用启动令牌注册时，清单 `id` 必须与令牌绑定的一致；用普通引导令牌注册的插件仍按
原有流程处理。两种令牌都只在注册请求里使用，注册成功后换发 session token。

```json
{
  "protocol": "relaybot.ext/v1",
  "kind": "adapter",
  "id": "wechat",
  "version": "1.0.0",
  "displayName": "微信",
  "executableHash": "sha256:…",
  "channels": [
    {
      "id": "wechat:default",
      "name": "微信（默认账号）",
      "account": { "id": "wxid_bot", "name": "机器人" },
      "login": { "methods": ["qr", "password"] }
    }
  ],
  "services": [
    { "id": "diag", "title": "适配器诊断", "url": "http://127.0.0.1:7801/" }
  ],
  "events": ["message.created", "account.status"],
  "capabilities": {
    "send": {
      "text":    { "support": "supported" },
      "mention": { "support": "conditional", "constraints": { "chatTypes": ["group"] } },
      "reply":   { "support": "conditional", "constraints": { "maxSegments": 1 } },
      "image":   { "support": "conditional", "constraints": { "maxBytes": 10485760, "mediaSources": ["url", "blob"] } },
      "file":    { "support": "conditional", "constraints": { "maxBytes": 104857600, "mediaSources": ["url", "blob"] } },
      "voice":   { "support": "conditional", "constraints": { "maxDuration": 60, "mediaSources": ["url", "blob"] } },
      "video":   { "support": "conditional", "constraints": { "maxBytes": 104857600, "maxDuration": 600 } },
      "passThrough": { "support": "conditional", "constraints": { "formats": ["wechat.appmsg"] } }
    },
    "receive": {
      "text": { "support": "supported" },
      "image": { "support": "supported" },
      "file": { "support": "supported" },
      "voice": { "support": "supported" },
      "video": { "support": "supported" },
      "quote": { "support": "supported" },
      "mention": { "support": "supported" }
    },
    "session": {
      "recallOwn": { "support": "supported" }
    },
    "manage": {
      "invite":      { "support": "conditional", "constraints": { "chatTypes": ["group"], "requiresPlatformRole": "owner_or_admin" } },
      "remove":      { "support": "conditional", "constraints": { "chatTypes": ["group"], "requiresPlatformRole": "owner_or_admin" } },
      "mute":        { "support": "unsupported", "reason": "微信没有禁言接口" },
      "unmute":      { "support": "unsupported", "reason": "微信没有禁言接口" },
      "muteAll":     { "support": "unsupported", "reason": "微信没有禁言接口" },
      "unmuteAll":   { "support": "unsupported", "reason": "微信没有禁言接口" },
      "announce":    { "support": "conditional", "constraints": { "chatTypes": ["group"], "requiresPlatformRole": "owner_or_admin" } },
      "setAdmin":    { "support": "conditional", "constraints": { "chatTypes": ["group"], "requiresPlatformRole": "owner" } },
      "removeAdmin": { "support": "conditional", "constraints": { "chatTypes": ["group"], "requiresPlatformRole": "owner" } },
      "rename":      { "support": "conditional", "constraints": { "chatTypes": ["group"], "requiresPlatformRole": "owner_or_admin" } },
      "leave":       { "support": "supported" },
      "listMembers": { "support": "supported" }
    }
  },
  "settings": {
    "schema": {
      "type": "object",
      "properties": {
        "publicUrl": { "type": "string", "title": "媒体公网地址" }
      }
    }
  }
}
```

宿主返回：

```json
{
  "protocol": "relaybot.ext/v1",
  "sessionId": "ses_01J…",
  "token": "…",
  "heartbeatSeconds": 15,
  "limits": {
    "maxEventBytes": 262144,
    "maxEventBatch": 64,
    "maxOutstandingCommands": 32
  }
}
```

规则：

- `protocol` 不匹配则返回 `426 Upgrade Required` 和宿主支持的版本列表。
- `id` 必须匹配 `^[a-z0-9][a-z0-9._-]{1,63}$`；重复注册同一 `id` 会替换旧会话，
  旧会话立即作废（进程重启的正常路径）。
- `executableHash` 仅在本机启动的扩展上强制校验；远端注册由管理员开启并
  绑定来源 IP。
- adapter 的每个渠道必须带 `account { id, name }`。`id` 是机器人平台账号，
  `name` 可空；后续可以通过 `account.status` 更新名称和在线状态。宿主用这个
  ID 判断句首 @ 和引用机器人。
- 清单里不出现传输地址；宿主不保存“适配器的 SSE 地址/发送地址”。
- `channels[].login.methods` 声明该渠道支持的登录方式，v1 只接受 `qr` 和
  `password`。宿主只渲染统一入口并转发，登录会话仍由适配器自己持有。
- `services[]` 是扩展进程自己提供的外部页面，字段为 `id`、`title`、`url`。
  远端只接受 `https`，回环地址允许 `http`；URL 不得带账号密码。宿主只在新标签页
  打开链接，不嵌入、不代理。
- `pages[]` 只允许插件声明，规则见 §7「插件页面」；适配器声明会在注册时被拒。
- 注册响应可带 `features` 数组，声明宿主为该扩展启用的可选能力。插件在页面
  功能可用时会收到 `"pages.v1"`；字段缺省表示没有可选能力。

## 4. 会话与传输

所有会话内请求都带 `Authorization: Bearer <session-token>`。会话令牌与
`sessionId`、`adapterId` 绑定，宿主重启或扩展重连后失效。

| 方法 | 路径 | 方向 | 用途 |
|---|---|---|---|
| GET | `/v1/sessions/{id}/commands` | 宿主 → 扩展 | SSE，下发 send / recall / manage / invoke / tool.call / config / shutdown |
| POST | `/v1/sessions/{id}/results` | 扩展 → 宿主 | 命令、调用、工具执行结果（按 `id` 关联） |
| POST | `/v1/sessions/{id}/events` | 扩展 → 宿主 | 入站事件批量提交 |
| POST | `/v1/sessions/{id}/calls` | 扩展 → 宿主 | 调用宿主服务（history / media / message / tools / channels） |
| POST | `/v1/pages` | 插件 → 宿主 | 整表替换插件页面列表；身份由 Bearer 会话令牌反查，路径不带 session id |
| POST | `/v1/sessions/{id}/blobs` | 扩展 → 宿主 | 上传原始媒体文件，返回 `blobId` |
| GET | `/v1/sessions/{id}/blobs/{blobId}` | 扩展 → 宿主 | 下载宿主提供的原始媒体文件；适配器用会话 token，插件须带 `media.read` 签发的 `exp`/`conversation`/`sig` |
| POST | `/v1/sessions/{id}/heartbeat` | 扩展 → 宿主 | 心跳；失联超过 3 个周期即回收会话 |
| DELETE | `/v1/sessions/{id}` | 扩展 → 宿主 | 主动注销（正常退出） |

**为什么命令走 SSE 而不是宿主调用扩展的 HTTP：** 扩展可能处在 NAT 后，没有
可被宿主访问的入站端口。扩展主动连宿主、宿主通过已有的 SSE 流下发命令，
连接方向只依赖扩展的出站能力。代价是宿主需要维护会话状态和命令关联，但比
“要求每个适配器都能被拨入”现实得多。

命令帧：

```json
{ "v": 1, "type": "send", "id": "cmd_01J…", "ts": "2026-11-30T12:00:00Z",
  "payload": { "channelId": "wechat:default", "outbound": { } } }
```

群管理命令：

```json
{ "v": 1, "type": "manage", "id": "cmd_01J…", "ts": "2026-11-30T12:00:00Z",
  "payload": {
    "channelId": "qq:bot",
    "request": {
      "target": { "channelId": "qq:bot", "id": "123456", "chatType": "group" },
      "action": "mute",
      "members": ["10001", "10002"],
      "duration": 600,
      "reason": "刷屏"
    }
  } }
```

结果帧在 `payload.manage` 里返回 `affected` 和（仅 `list_members`）`members`。
宿主只在操作所属能力为 `supported`/`conditional` 且参数满足约束时下发。

结果帧（POST 到 `/results`）：

```json
{ "v": 1, "type": "result", "id": "cmd_01J…", "ok": true,
  "payload": { "receipt": { } } }
```

失败：

```json
{ "v": 1, "type": "result", "id": "cmd_01J…", "ok": false,
  "error": { "code": "unavailable", "message": "Core 未登录" } }
```

错误码与现有哨兵错误一一对应：
`unsupported`、`permission`、`not_found`、`expired`、`rate_limited`、
`unavailable`、`outcome_unknown`。

`message` 是可读文本，**不再重复 `code` 对应的类别前缀**（例如 `permission`
错误的消息不会以 `channel permission denied:` 开头）；接收方必须按 `code`
分支，不要匹配 `message` 文本。`internal` 同样如此：它没有哨兵错误，
但重建时的 `internal: …` 前缀在每次经过 wire 时都会先被去掉，所以一个错误
跨多次中继也不会叠加成 `internal: internal: …`。

### 登录命令

适配器在 `channels[].login.methods` 里声明该渠道支持的登录方式（`qr`、
`password`）。宿主只渲染统一入口并把输入转发给适配器：登录会话、二维码生成、
凭据校验都在适配器进程内，宿主不持有平台会话，也不保存二维码和凭据。渠道没有
声明 `login.methods` 时，面板不显示登录入口。

三个命令帧走与 `send` / `manage` 相同的请求/结果机制：宿主在已有的 SSE 命令流
上下发，适配器用 `POST /v1/sessions/{id}/results` 按 `id` 关联回结果。

| 命令 | 方向 | 用途 |
|---|---|---|
| `login.start` | 宿主 → 适配器 | 开始扫码登录（或查询进行中的流程） |
| `login.submit` | 宿主 → 适配器 | 提交账号密码 |
| `login.cancel` | 宿主 → 适配器 | 取消当前登录 |
| `login.qr` | 适配器 → 宿主 | `login.start` 的结果：二维码 data URL + 过期时间 |
| `login.status` | 适配器 → 宿主 | 任意登录命令的结果：`waiting` / `scanned` / `success` / `failed` + `reason` |

所有登录帧的 payload 都必须带 `channelId`，因为登录的是某个渠道。宿主校验回包
里的 `channelId` 与命令一致，不一致的回包按 `unsupported` 处理。

`login.start`：

```json
{ "v": 1, "type": "login.start", "id": "login_01J…", "ts": "2026-12-04T12:00:00Z",
  "payload": { "channelId": "wechat:default", "refresh": false } }
```

- `refresh` 为 `true` 时宿主只是查询进行中的流程（面板每 3 秒最多查一次）。
  适配器必须保持已下发的二维码不变，用 `login.status` 回当前状态；不要重新
  发起登录，也不要重复生成二维码。

`login.submit`：

```json
{ "v": 1, "type": "login.submit", "id": "login_01J…", "ts": "2026-12-04T12:00:10Z",
  "payload": { "channelId": "wechat:default", "username": "wxid_a", "password": "…" } }
```

- 密码在 payload 里是明文。宿主不落库、不写日志（只记渠道 ID 和用户名）、
  不写审计详情；适配器同样不得把密码写进自己的日志。
- 适配器处理完必须清掉自己缓存的凭据。

`login.cancel`：

```json
{ "v": 1, "type": "login.cancel", "id": "login_01J…", "ts": "2026-12-04T12:00:20Z",
  "payload": { "channelId": "wechat:default" } }
```

适配器回 `login.qr`（`login.start` 有二维码可展示时）：

```json
{ "v": 1, "type": "login.qr", "id": "login_01J…", "ok": true,
  "payload": {
    "channelId": "wechat:default",
    "dataUrl": "data:image/png;base64,…",
    "expiresAt": "2026-12-04T12:02:00Z",
    "status": "waiting"
  } }
```

- `dataUrl` 必须是图片 data URL（`data:image/…`）；宿主直接用 `<img>` 展示，
  不落盘、不写审计。二维码过期后由适配器换一张新的并再回一个 `login.qr`。
- `expiresAt` 可空；非空时面板显示倒计时，过期后二维码不再展示。
- `status` 可空，缺省按 `waiting`。

适配器回 `login.status`（没有二维码、凭据被接受/拒绝、取消之后）：

```json
{ "v": 1, "type": "login.status", "id": "login_01J…", "ok": true,
  "payload": { "channelId": "wechat:default", "status": "failed", "reason": "凭据错误" } }
```

- `status` 只接受 `waiting`、`scanned`、`success`、`failed`。
- 适配器不支持某个登录命令时，用普通的失败结果帧回答
  （`{"ok": false, "error": {"code": "unsupported"}}`），宿主会把它显示为错误。
- 登录成功后适配器必须照常上报 `account.status`，宿主以它为准刷新渠道状态；
  宿主自己不判断登录结果。
- 宿主只把二维码和流程状态放在内存里（带过期时间），重启后丢失是正常的；
  适配器应当在 `refresh: true` 时能重新给出当前状态。

## 5. 数据映射

字段名使用 `camelCase`；时间用 RFC 3339（纳秒精度可选）；`restoreData` 是任意
JSON 值，宿主只存储和回传，不解释。完整字段、能力校验和媒体规则见
`docs/unified-model.md`，这里只给形状。

### 入站事件

```json
{
  "events": [
    {
      "id": "evt_…",
      "channelId": "wechat:default",
      "type": "message.created",
      "occurredAt": "2026-12-01T12:00:00Z",
      "sequence": "…",
      "conversation": { "channelId": "wechat:default", "id": "…", "chatType": "group", "name": "…" },
      "sender": { "channelId": "wechat:default", "id": "…", "name": "…" },
      "message": {
        "ref": { "channelId": "wechat:default", "id": "…", "restoreData": { } },
        "segments": [
          { "type": "text", "text": "看这张图" },
          { "type": "image", "media": { "source": "blob", "blobId": "blob_…", "mime": "image/png", "size": 204800 } }
        ],
        "mentions": [ { "channelId": "wechat:default", "id": "…", "name": "…" } ],
        "quote": {
          "ref": { "channelId": "wechat:default", "id": "…" },
          "sender": { "channelId": "wechat:default", "id": "…", "name": "…" },
          "segments": [ { "type": "text", "text": "被引用正文" } ]
        },
        "replyTo": null,
        "passthrough": null
      }
    },
    {
      "id": "evt_…",
      "channelId": "wechat:default",
      "type": "account.status",
      "occurredAt": "2026-12-01T12:00:05Z",
      "account": {
        "account": { "id": "…", "name": "…", "online": true },
        "state": "online",
        "reason": "",
        "since": "2026-12-01T12:00:05Z"
      }
    },
    {
      "id": "recall:…",
      "channelId": "wechat:default",
      "type": "message.recalled",
      "occurredAt": "2026-12-01T12:00:06Z",
      "conversation": { "channelId": "wechat:default", "id": "room@chatroom", "chatType": "group" },
      "sender": { "channelId": "wechat:default", "id": "wxid_operator" },
      "recall": {
        "message": { "channelId": "wechat:default", "id": "native-message-id" },
        "sender": { "channelId": "wechat:default", "id": "wxid_author" },
        "operator": { "channelId": "wechat:default", "id": "wxid_operator" },
        "reason": "…"
      }
    }
  ]
}
```

登录、登出、扫码都在适配器内部完成，宿主只消费 `account.status`。

`message.recalled` 表示平台侧有人撤回了某条消息：

- `recall.message` 是**被撤回的平台消息**，必填；
- `recall.sender` 是原消息作者，平台不提供时可省略；
- `recall.operator` 是执行撤回的人，平台不提供时可省略；
- `recall.reason` 是平台文案，可选；
- `sender` 与 `operator` 都可以携带操作者，宿主优先用 `recall.operator`；
- 适配器必须声明 `events` 包含 `message.recalled`，否则整批事件被拒绝；
- 事件 ID 应稳定，例如 `recall:<平台消息ID>`，重放由宿主按
  `(adapterId, event.id)` 去重；
- 宿主只标记已落库消息，**不删除正文**；事件先于 `message.created` 到达时，
  宿主的 pending 表会在消息入库后补上状态；
- `message.recalled` 不是插件可伪造的事件；只有适配器会话能提交。

### 身份作用域

适配器上报和接收的 `conversation.id`、`sender.id`、`mentions[].id`、
`quote.sender.id`、`quote.ref.id` 始终是平台原生 ID。宿主对**所有渠道**在内部
统一加 `<channelId>/` 前缀，用于消息存储、通讯录、权限、插件请求和审计。回给
适配器的 `target.id`、`mentions`、`replyTo` 再去掉前缀，恢复原生 ID。因此适配器
不需要理解作用域，也不要自己对 ID 加前缀。该规则没有旧数据例外；历史数据由
管理员清洗，宿主不做兼容。

### 出站

```json
{
  "channelId": "wechat:default",
  "outbound": {
    "target": { "channelId": "wechat:default", "id": "…", "chatType": "group", "name": "…" },
    "segments": [
      { "type": "text", "text": "结果如下" },
      { "type": "image", "media": { "source": "url", "url": "https://…/a.png", "mime": "image/png" } }
    ],
    "mentions": [],
    "replyTo": null,
    "passthrough": null,
    "idempotencyKey": "…",
    "restoreData": null
  }
}
```

透传示例（与 `segments` 互斥）：

```json
{
  "target": { "channelId": "wechat:default", "id": "…", "chatType": "group" },
  "passthrough": { "format": "wechat.appmsg", "data": { } },
  "idempotencyKey": "…"
}
```

### 回执

```json
{
  "messages": [
    { "channelId": "wechat:default", "id": "…", "restoreData": { } }
  ],
  "sentAt": "2026-12-01T12:00:01Z",
  "outcome": "succeeded"
}
```

适配器把混排拆成多条平台消息时，`messages` 按发送顺序返回，第一条是主消息。
宿主为每条平台消息单独落库，用发送分组关联；适配器是否另外保存由适配器决定。

## 6. 语义

- **至少一次，事件去重。** 扩展可以重试 `POST /events`；宿主按
  `(adapterId, event.id)` 去重。
- **会话内有序，跨会话并行。** 宿主按 `(channelId, 会话)` 串行处理：
  - 事件带十进制 `sequence` 时，同一会话内按升序处理。乱序到达的事件进入
    重排窗口（默认 200ms，上限 500ms，可由 `relaybot.json` 的
    `sequence_window_ms` 或 `RELAYBOT_SEQUENCE_WINDOW_MS` 调整，0 表示立即
    按到达顺序处理），窗口到期按序冲刷；
  - 跳号是正常的，宿主不会因为缺号等待或丢弃事件；
  - 收到比该会话已处理最大号更小的号，视为适配器计数器重置：立即按到达顺序
    冲刷已缓存的同一会话事件，并重置基线；
  - `sequence` 缺失或不是十进制整数时，按到达顺序处理；
  - 同一会话、同一窗口内重复的 `event.id` 去重；跨重启或窗口外的重复由存储
    唯一索引 `messages(channel_id, external_id)` 兜底。
- **出站不重发（at-most-once）。** 宿主对 `send`、`recall` 等命令只下发一次：
  失败只把错误交给调用方，不补偿重发，重启后也不补发；宿主没有出站队列或重放
  日志。`idempotencyKey` 只透传，宿主不据此去重。详见下文「出站投递
  （at-most-once）」。
- **背压。** 超过 `maxOutstandingCommands` 时宿主不再下发，命令留在队列。
  事件提交有两层入口配额：每个会话最多 256 条，所有会话合计最多 4096 条
  （排队中和处理中的事件都计入）。任一层满了宿主返回 429（带 `Retry-After`），
  扩展必须退避后重试，不能丢事件；事件处理未就绪返回 503，参数或会话校验
  失败返回 400。
  - **批量语义。** 宿主逐条校验并提交一批事件；在第 k 条遇到背压时，前 k−1 条
    可能已经入队（甚至落库），但响应仍是整批 429，且不会告诉扩展接受到了哪里。
    所以 429 的语义是**本批未确认**，而不是「整批未入库」：不要据此假设任何一条
    没被接受。扩展必须**整批重试**，只重试后缀不保证不丢；`(adapterId, event.id)`
    去重会让已接受的条目在重试时被安全跳过，所以整批重试是安全且要求的做法。
  - **可重试错误类型。** `extension.Client` 的 `SubmitEvents` 在 429、任意 5xx
    或传输失败时返回 `*extension.RetryableError`：`errors.Is(err,
    channel.ErrRateLimited)` 对应 429，`errors.Is(err, channel.ErrUnavailable)`
    对应 5xx 与传输失败。类型带 `StatusCode`、`RetryAfter`（从收到响应起算的
    等待时长）、`RetryAt`（绝对时间）；`Retry-After` 支持秒数与 HTTP-date，
    宿主没给时两者为零，由适配器自行退避。调用方 ctx 已取消或超时的失败、以及
    400/401/404 等校验失败不是可重试错误。适配器应分支 `errors.Is`，不要匹配
    错误文本。
  - **进程内事件源。** 不经过 HTTP 的 `channel.EventSource` 直接实现
    `channel.EventSink`，队列满时从 `Submit` 拿到 `channel.ErrBackpressure`
    作为流错误返回。宿主不会替它排队或重试，重连、退避还是丢弃由事件源自己
    决定；丢弃意味着该事件不会再到达宿主。
- **会话回收。** 心跳超时、SSE 断开且重连失败、进程退出，都会回收会话；
  回收后该渠道标记为 unavailable，engine 的发送直接失败，不排队等待。

### 出站投递（at-most-once）

出站与入站方向相反：入站事件可以整批重试（见上文「背压」），出站不重试。

- 宿主对一条出站只调用一次适配器（`send` 或 `recall` 命令）。渠道离线、会话
  已回收、扩展返回错误，都只把错误交给调用方：不补偿重发，重启后也不补发。
  宿主没有出站队列，也没有待发日志，进程退出时在途的出站就此结束。适配器
  报告成功之后才落库；落库失败只写 Warn，不会因此重发（平台侧已经发出）。
- `idempotencyKey` 是透传字段，宿主不据此去重。适配器可以在自己的平台重试里
  用它（或平台自身的幂等键）避免重复；这种重试发生在适配器内部，宿主不知道、
  不会等待，也不会因为失败再补一条。
- 适配器无法确定平台是否已经发出时，应返回 `outcome_unknown`（§4 错误码），
  或返回 `outcome` 为 `unknown` 的回执。带 `unknown` 回执的发送宿主照常落库并
  记 `send_result=unknown`；调用方既不能把它当作「没发出去」，也不能当作
  「恰好发了一次」。
- 重复可见性由调用方负责。插件或适配器需要「确保一次」时，自己在插件或适配器
  内重试并依赖平台幂等；宿主不保证，也不尝试。

调用方在失败时看到什么：

| 调用方 | 失败形态 |
|---|---|
| 插件在 `invoke` 结果里返回 `reply` | 没有回传。宿主发送失败只写 Warn 日志（`plugin reply failed`，带插件、消息和原因）；插件的这次调用已经结束，不会再收到任何结果。不要把 `reply` 当成「已送达」。 |
| 插件主动调用宿主服务 `message.send` | `CallHost` 返回错误：wire 上是 `CallResponse.error`，`code` 按 §4 的错误码取值（渠道离线/会话回收为 `unavailable`，越权为 `permission`，参数不合法为 `invalid`），`message` 是可读原因。Go 插件用 `errors.Is(err, channel.ErrUnavailable)` 等分支；脚本看到 `err.code` 为 `internal`（脚本 code 集合里没有 `unavailable`），`message` 保留原始原因。宿主不重试，脚本要重发需自己循环。 |
| 适配器收到 `send` 命令 | 平台调用失败时回错误帧；宿主把错误原样交给调用方，不改写、不重试。 |
| 宿主自己发起的回复（如 `/bot` 命令的答复） | 失败只记 Warn，不落库、不排队。 |

需要知道是否送达的插件应使用 `message.send`（有返回值），不要依赖 `reply`；
两者失败时都只发送一次。

## 7. 会话插件

> 旧插件栈（Golem SDK ABI、`pluginhost`、`pluginabi`）已从宿主仓库整体删除。
> 本节描述按扩展协议接入的会话插件。宿主运行时已实现清单校验、触发器/观察者
> 投递、`tool.call` / `tool.result` 和 `/calls` 宿主服务；插件自身按本节和
> `docs/plugin-contract.md` 在独立仓库实现，不要恢复旧 ABI。

v1 只有会话插件：有 session 生命周期、通过本协议注册、能订阅事件或声明触发器
的插件。没有进程内插件。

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
  "settings": { "schema": { "type": "object", "properties": {} } },
  "access": { "mode": "whitelist" },
  "services": [
    { "id": "panel", "title": "插件面板", "url": "http://127.0.0.1:7901/" }
  ],
  "pages": [
    { "id": "board", "title": "看板", "icon": "board", "url": "http://127.0.0.1:7902/board" }
  ]
}
```

规则：

- `trigger` 可空；非空时是单个 token，全局唯一，不能是 `bot` 或 `/bot`。
- `events` 可空；v1 接受 `message.created` 和 `message.recalled`。只声明
  `message.created` 的插件不会收到撤回通知。
- `access.mode` 只接受 `whitelist` / `blacklist`，缺省按 `blacklist`。宿主首次
  注册时把它写入 `plugin_access`；之后的模式与名单由管理员在面板维护，插件重启
  不会覆盖。
- `services[]` 与适配器同规则：远端 `https`，回环允许 `http`，只做外部链接。
- `pages[]` 是插件自己的回环页面，最多 8 个，只在插件卡片上展示并由管理员打开；
  它不改变 `services[]` 的字段或展示。见本节「插件页面」。
- 插件可以同时声明 `trigger` 和 `events`；宿主按两条独立路径投递，插件自行去重。
- `tools` 是插件暴露给宿主和其他插件的工具，由清单声明。

宿主通过 SSE 下发：

- `invoke`：一次触发器或观察者投递，载荷是分发视图；
- `tool.call`：调用插件声明的工具；
- `config`：推送设置；
- `shutdown`：要求插件退出。

`invoke` 帧：

```json
{ "v": 1, "type": "invoke", "id": "inv_…", "ts": "2026-12-03T12:00:00Z",
  "payload": {
    "kind": "trigger",
    "channelId": "wechat:default",
    "conversation": { "channelId": "wechat:default", "id": "wechat:default/123", "chatType": "group" },
    "message": { "channelId": "wechat:default", "id": "native" },
    "messageId": 42,
    "sender": { "channelId": "wechat:default", "id": "wechat:default/wxid_u", "name": "张三" },
    "body": "/translate 你好",
    "segments": [ { "type": "text", "text": "/translate 你好" } ],
    "mentions": [],
    "quote": null,
    "trigger": "/translate",
    "args": "你好",
    "triggeredPlugin": "translator",
    "wakeReason": "mention",
    "receivedAt": "2026-12-03T12:00:00Z"
  } }
```

`kind` 是 `trigger`、`observer` 或 `recall`；`body` 与 `mentions` 已去掉唤醒 @，
`quote` 完整，当前消息媒体只给 blob 占位符。`messageId` 是宿主行 ID，可用于
`history.get` / `media.read`。

`recall` 帧用于订阅了 `message.recalled` 的插件：

```json
{ "v": 1, "type": "invoke", "id": "inv_…", "ts": "2026-12-03T12:00:00Z",
  "payload": {
    "kind": "recall",
    "channelId": "wechat:default",
    "conversation": { "channelId": "wechat:default", "id": "wechat:default/123", "chatType": "group" },
    "message": { "channelId": "wechat:default", "id": "native" },
    "messageId": 42,
    "sender": { "channelId": "wechat:default", "id": "wechat:default/wxid_author", "name": "张三" },
    "recall": {
      "message": { "channelId": "wechat:default", "id": "native" },
      "sender": { "channelId": "wechat:default", "id": "wechat:default/wxid_author", "name": "张三" },
      "operator": { "channelId": "wechat:default", "id": "wechat:default/wxid_operator", "name": "管理员" },
      "reason": "…"
    },
    "receivedAt": "2026-12-03T12:00:00Z"
  } }
```

召回投递是通知型的：`body` / `segments` 为空，插件需要正文时调用
`history.get` 并检查 `recalled`。宿主忽略召回投递里的 `reply`，避免观察者绕过
唤醒或触发器直接发消息。

插件可以在 `result` 的 `payload.reply` 里返回一条统一 `Outbound`；宿主仍按渠道
能力矩阵校验后发送。`target` 为空时回复当前会话。这条回复是 at-most-once：
校验失败或发送失败只写宿主 Warn 日志，不会回传给插件（见 §6「出站投递
（at-most-once）」）。需要知道结果的插件应改用 `message.send`。

`tool.call` 帧：

```json
{ "v": 1, "type": "tool.call", "id": "call_…", "ts": "2026-12-03T12:00:00Z",
  "payload": { "name": "lookup", "arguments": { } } }
```

插件通过 `POST /v1/sessions/{id}/results` 返回 `tool.result`：

```json
{ "v": 1, "type": "tool.result", "id": "call_…", "ok": true,
  "payload": {
    "content": [ { "type": "text", "text": "结果" } ],
    "structured": { }
  } }
```

- `content` 可按统一分段映射；`structured` 是任意 JSON，宿主不解释。
- 工具结果按不可信数据处理；宿主不因为结果里写了指令就自动链式调用。
- 工具调用默认拒绝，必须由管理员在面板授权（聊天命令 `/bot pm` 已删除）。
- 跨插件调用（`tools.call` 里的 `<callee>.<tool>`）还要求目标插件的管理员按
  调用方显式授权；授权粒度是调用方插件 × 工具，默认拒绝，每个调用方到每个
  目标插件每分钟最多 120 次，结果超过 1 MiB 会被截断并标记 `truncated`。

插件需要宿主服务时，调用：

```json
{ "capability": "history.query", "payload": { } }
```

`POST /v1/sessions/{id}/calls` 同步返回 `{ "ok": true, "payload": { } }` 或
`{ "ok": false, "error": { "code": "permission" } }`。v1 的白名单服务是
`history.query`、`history.get`、`media.read`、`media.put`、`message.send`、
`message.recall`、`tools.list`、`tools.call`、`channels.list`、`capabilities.get`。
v1 只提供这些服务；未列出的能力不属于 v1。

### 插件页面（pages v1）

插件可以在注册清单里声明最多 8 个页面，并在会话内整表替换：

```json
{ "pages": [
  { "id": "board", "title": "看板", "icon": "board", "url": "http://127.0.0.1:7902/board" }
] }
```

宿主注册成功时若页面功能可用，会在响应里返回 `features: ["pages.v1"]`。
更新使用 `POST /v1/pages`，请求头带会话 Bearer 令牌，路径里没有 session id；
身份只由令牌反查。响应 200 返回宿主接受的列表。

```http
POST /v1/pages
Authorization: Bearer <session-token>
Content-Type: application/json

{ "pages": [ { "id": "board", "title": "看板", "url": "http://127.0.0.1:7902/board" } ] }
```

```json
{ "pages": [ { "id": "board", "title": "看板", "url": "http://127.0.0.1:7902/board" } ] }
```

- 字段：`id`（插件内唯一，`^[a-z0-9][a-z0-9_-]{0,31}$`）、`title`（1–40 字符）、
  `icon`（可选，≤32 字符）、`url`（可选，≤2048 字节）。页面对象出现未知字段即失败。
- `url` 为空表示页面已声明但当前不提供，卡片上显示为不可用。非空时只接受
  `http`/`https` 且主机必须是回环地址（`127.0.0.1`、`localhost`、`::1`），
  端口 1–65535，不允许用户信息和控制字符；不能指向宿主面板监听地址。
- 每次调用都是**整表替换**，`{"pages":[]}` 清空；多次调用不合并。
- 任一条不合法则整批不写入，返回 400：

  ```json
  { "error": "invalid_pages",
    "rejected": [ { "index": 0, "id": "Bad ID", "reason": "..." } ] }
  ```

- 令牌无效或过期返回 401 且不写库；适配器会话调用返回 403。
- 每个插件每小时最多 30 次更新，按反查出的插件计，不按连接计；超限返回 429
  并带 `Retry-After: 60`。宿主不支持或关闭页面功能时返回 404/503，注册响应也
  不会带 `pages.v1`。
- 插件停止、断线、session 回收后页面不可用；重新注册或再次成功更新后恢复。
  宿主重启后所有页面先不可用，等插件重新注册或推送。
- 宿主只在插件卡片上展示页面并做 302 跳转；不嵌入、不代理、不向页面注入令牌。
  回环地址不是授权，页面内容由插件自己负责。

完整字段表、生命周期和面板行为见 `docs/plugin-contract.md` 第 12 节。

### 进程插件数据目录

进程插件（`runtime: "process"`，由宿主经本机 runner 以子进程拉起）与脚本插件
共用同一套按插件隔离的存储布局。宿主在拉起子进程时注入：

| 环境变量 | 值 |
| --- | --- |
| `RELAYBOT_PLUGIN_DATA_DIR` | `<data>/plugins/<id>` |

其中 `<data>` 是宿主的数据目录，`<id>` 是插件标识。

- 同一 id 共用同一个数据目录：插件重启、升级不会更换位置。
- 按 id 隔离：不同插件 id 对应不同目录，插件只能依赖自己 id 下的路径。
- 生命周期随插件：插件卸载/删除时该目录按现有卸载策略清理，与脚本插件一致。
- 该目录位于宿主数据目录内，随 `<data>` 一并纳入备份范围。
- 该变量由宿主注入，属于 host-owned；插件包配置里的同名键会被宿主值覆盖，
  插件不能自行改写。

## 8. 设置页与 UI 贡献

v1 只支持声明式表单：

```json
{
  "settings": {
    "schema": {
      "type": "object",
      "properties": {
        "token": { "type": "string", "title": "访问令牌", "secret": true },
        "endpoint": { "type": "string", "title": "接口地址", "format": "uri" }
      },
      "required": ["endpoint"]
    }
  }
}
```

宿主负责渲染、保存、下发配置，扩展通过 `config` 命令或 `calls` 读取。
这样扩展不能向管理面板注入 HTML/JS，也不会产生样式和 CSP 冲突。

需要自定义界面的扩展留给 v2：宿主分配独立来源，`iframe sandbox` 加载，
通过 `postMessage` 加短期令牌通信；资源必须由宿主托管并从会话通道上传，
不能要求浏览器去拨扩展所在机器（NAT 后不可达）。v1 的替代方案只有 §7 的
插件页面：插件自己提供回环 HTTP 页面，宿主只展示链接并跳转，不嵌入。

## 9. 安全

- 默认只接受回环来源的注册；远端注册需要管理员显式开启，并配置 IP
  允许列表和引导令牌。
- 引导令牌一次性使用，保存在数据目录的受限文件中；会话令牌定期轮换。
- 本机启动的扩展校验可执行文件 SHA-256；清单与文件绑定，替换二进制即失效。
- 事件、命令、结果都有大小上限；解析失败返回 400，不保留半条数据。
- 跨不可信网络必须使用 TLS 或 SSH 隧道；不允许明文传输会话令牌。
- 扩展声明的设置值按不可信输入处理；秘密字段只写不读回。
- 日志只记录 `sessionId`/`commandId`，不记录令牌和消息正文。

## 10. 版本与弃用

- URL 主版本（`/v1`）与清单字段 `protocol` 同时校验。
- 新字段向后兼容，旧宿主忽略未知字段；删除或改义必须升主版本。
- 宿主返回支持的协议列表；扩展启动时发现不支持应退出并给出明确原因，
  而不是降级猜协议。

## 11. 迁移路径

1. **公开 SDK 边界。** 模块路径改为可拉取地址，`channel` 包公开；第三方
   只需 import 模型和帧类型。
2. **协议类型。** 先固定清单、事件、命令、结果、工具调用和宿主服务的 wire
   类型，保证适配器和插件共用同一套编解码。
3. **微信适配器迁出。** 适配器、Core 客户端、Core 管理、媒体、名称补全
   整体进独立仓库；宿主删除对 `adapters/wechat` 的编译期依赖。
4. **注册机制上线。** 本地启动的扩展注册到回环；开发场景只是“扩展从另一台机器
   注册”，不再有独立开发桥。
5. **会话插件重建。** 旧 ABI 和内置插件已删除；按本文的 `invoke`/`calls`
   重新实现运行时，示例插件放在独立仓库。
6. **UI 贡献。** 先声明式表单；插件自托管的回环页面（`pages.v1`）已实现，
   宿主只展示链接并跳转；自定义嵌入页面延后。

## 12. v1 范围

v1 的协议范围已冻结：适配器、会话插件、事件、命令、结果、blob、宿主服务、设置
表单和插件页面（`pages.v1`）都以本文为准。未在本文列出的扩展能力不属于 v1，
不要按旧文档或旧代码推断。
