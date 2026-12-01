# RelayBot 扩展协议（v1）

> 状态：宿主服务端与扩展客户端骨架已实现。`internal/extserver` 提供注册、
> SSE 命令流、事件/结果/心跳和 blob 中转；`channel/extension` 提供扩展侧
> 客户端。协议仍处于 v1 冻结前阶段，字段变更按本文的版本规则处理。
>
> 目标是把适配器和插件从宿主仓库里解耦出去：第三方在自己的仓库里实现、
> 独立发版，宿主运行时加载，不需要重编译或重启。
>
> 本文只定义 HTTP + SSE + JSON 协议和注册清单。部署、域名、反向代理、服务
> 编排都不属于本协议。
>
> 统一模型里的能力矩阵、分段、媒体来源、透传和账户状态见
> `docs/unified-model.md`；本文只描述它们如何上线。插件分“会话插件”和
> “MCP 工具插件”两类，边界和注册方式见 `docs/plugin-contract.md`。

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
插件同理，只是帧类型不同。

## 3. 注册

`POST /v1/register`，请求头 `Authorization: Bearer <bootstrap-token>`。

```json
{
  "protocol": "relaybot.ext/v1",
  "kind": "adapter",
  "id": "wechat",
  "version": "1.0.0",
  "displayName": "微信",
  "executableHash": "sha256:…",
  "channels": [
    { "id": "wechat:default", "name": "微信（默认账号）" }
  ],
  "events": ["message.created", "message.recalled", "account.status"],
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
- 清单里的 URL 不再出现。宿主不再保存“适配器的 SSE 地址/发送地址”。

## 4. 会话与传输

所有会话内请求都带 `Authorization: Bearer <session-token>`。会话令牌与
`sessionId`、`adapterId` 绑定，宿主重启或扩展重连后失效。

| 方法 | 路径 | 方向 | 用途 |
|---|---|---|---|
| GET | `/v1/sessions/{id}/commands` | 宿主 → 扩展 | SSE，下发 send / recall / manage / config / shutdown |
| POST | `/v1/sessions/{id}/results` | 扩展 → 宿主 | 命令执行结果（按 `commandId` 关联） |
| POST | `/v1/sessions/{id}/events` | 扩展 → 宿主 | 入站事件批量提交 |
| POST | `/v1/sessions/{id}/blobs` | 扩展 → 宿主 | 上传原始媒体文件，返回 `blobId` |
| GET | `/v1/sessions/{id}/blobs/{blobId}` | 扩展 → 宿主 | 下载宿主提供的原始媒体文件 |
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
        "mentionedBot": true,
        "quotedBot": false,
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
    }
  ]
}
```

登录、登出、扫码都在适配器内部完成，宿主只消费 `account.status`。

### 身份作用域

适配器上报和接收的 `conversation.id`、`sender.id`、`mentions[].id` 始终是平台原生 ID。
宿主对非 legacy 渠道（除微信以外的渠道）在内部统一加 `<channelId>/` 前缀，用于消息存储、
通讯录、ACL、角色、插件请求和记忆隔离；WeChat 保留原样以兼容已有数据。回给适配器的
`target.id`、`mentions` 再去掉前缀，恢复原生 ID。因此适配器不需要理解作用域，也不要
自己对 ID 加前缀。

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
  `(adapterId, event.id)` 去重。事件内的顺序以 `sequence` 为准，不依赖
  HTTP 到达顺序。
- **命令幂等。** 宿主重发同一 `commandId`；扩展必须返回同样的结果或安全地
  重复执行。`send` 的幂等由扩展自己保证，宿主不代替它。
- **背压。** 超过 `maxOutstandingCommands` 时宿主不再下发，命令留在队列；
  扩展事件提交返回 429 时必须退避重试，不能丢事件。
- **会话回收。** 心跳超时、SSE 断开且重连失败、进程退出，都会回收会话；
  回收后该渠道标记为 unavailable，engine 的发送直接失败，不排队等待。

## 7. 会话插件

本节描述**会话插件**：有 session 生命周期、订阅事件、能产生 IM 动作的插件。
只提供请求-响应工具、不观察事件流的插件是**工具插件**，走 MCP，不注册
扩展 session；两类插件的完整边界见 `docs/plugin-contract.md`。

会话插件与适配器共用注册、会话、鉴权、设置页，但帧不同：

- 插件清单声明 `commands`（斜杠命令）、`keywords`、`wakeWords`、`events`、`settings`。
- `events` 非空表示插件需要持续观察事件流；这是会话插件与工具插件的主要分界。
- 宿主通过 SSE 下发 `invoke` 帧，插件用 `result` 帧返回。
- 插件需要宿主能力（存储、配置、HTTP、发消息）时，调用宿主的
  `POST /v1/sessions/{id}/calls`，同步返回：

```json
{ "v": 1, "type": "call", "id": "call_…",
  "capability": "storage.get", "payload": { "key": "…" } }
```

  v1 只开放白名单能力，逐个方法定义；不提供通用代理。

会话插件可以在同一进程内额外启动 MCP server，把自己暴露成工具插件；两种
接口共享进程内状态，但 session token 和 MCP 连接各自独立鉴权。

**这一步意味着现有 Golem SDK 依赖要从插件运行时里移除。** 平台核心
（`pluginhost`、`engine`、`store`、`web` 等）已经只依赖
`internal/pluginabi`；SDK 只留在 `adapters/golemplugin` 的运行时、宿主能力和
开发桥里。迁移完成后插件进程也改走扩展协议，宿主仓库即可删除
`third_party/`。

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
不能要求浏览器去拨扩展所在机器（NAT 后不可达）。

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
2. **协议类型与本地实现。** 先在宿主内实现“进程内扩展”适配同一个接口，
   保证 engine 不感知扩展是进程内还是进程外。
3. **微信适配器迁出。** 适配器、Core 客户端、Core 管理、媒体、名称补全
   整体进独立仓库；宿主删除 `adapters/` 和 Golem SDK 依赖。
4. **注册机制上线。** 本地启动的扩展注册到回环；删除 `devbridge`/`devhost`，
   开发场景只是“扩展从另一台机器注册”，不再有独立机制。
5. **插件 ABI 自有化。** 用本文的 `invoke`/`calls` 替换 go-plugin；
   `echo`/`archive` 转为示例或独立仓库。
6. **UI 贡献。** 先声明式表单；自定义页面延后。

## 12. 待定

- 插件 ABI 用 HTTP/JSON 还是自定义 gRPC/protobuf（性能与调试体验的权衡）。
- 多账号是否允许一个适配器进程注册多个渠道实例（清单已预留）。
- `media` 上传：宿主托管大文件并用短期 URL 让适配器拉取，还是继续要求
  公网 URL（当前是后者）。
