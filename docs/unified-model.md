# 统一模型 v2：能力、消息与媒体

> 状态：设计确认稿。协议尚未发布，以下改动按“一次性改到位”处理，不保留兼容层。
> 协议帧和注册见 `docs/extension-protocol.md`。

## 0. 已确认的决策

- 接收侧能力和 `conditional` 约束现在就定。
- 登录、登出、扫码等流程完全由适配器负责；宿主只接收状态上报。
- 入站和出站都支持：文本、图片、语音、文件、视频，以及图文/图文视频混排。
- 媒体来源二选一：公网可访问 URL，或原始文件（通过宿主中转的 blob）。
- 混排如何实现由适配器决定：可以合成一条消息，也可以拆成多条；模型只规定顺序。
- 出站提供透传通道，用于平台特有格式；透传内容宿主不解释。
- 宿主保存所有消息；适配器自己存不存、怎么存，由适配器决定。
- `Mentions` 可以和混排一起使用，不再限制为单段文本。
- 原始文件整文件传输，不支持断点续传。
- 入站透传不需要在清单里声明格式，宿主按不透明内容存储。

## 1. 能力矩阵 v2

能力按三个维度分组。每个字段仍是 `Capability`，但增加了机器可读的约束。

```go
type Capabilities struct {
    Send    SendCapabilities
    Receive ReceiveCapabilities
    Session SessionCapabilities
    Manage  ManageCapabilities
}

type SendCapabilities struct {
    Text        Capability
    Mention     Capability
    Reply       Capability
    Image       Capability
    File        Capability
    Voice       Capability
    Video       Capability
    PassThrough Capability
}

type ReceiveCapabilities struct {
    Text    Capability
    Image   Capability
    File    Capability
    Voice   Capability
    Video   Capability
    Quote   Capability // 能上报被引用消息
    Mention Capability // 能上报 @ 关系与机器人是否被 @
}

type SessionCapabilities struct {
    RecallOwn Capability
}

type ManageCapabilities struct {
    Invite      Capability // 拉人入群
    Remove      Capability // 踢人
    Mute        Capability // 禁言
    Unmute      Capability // 解除禁言
    MuteAll     Capability // 全员禁言
    UnmuteAll   Capability // 解除全员禁言
    Announce    Capability // 群公告
    SetAdmin    Capability // 设置管理员
    RemoveAdmin Capability // 取消管理员
    Rename      Capability // 修改群名
    Leave       Capability // 机器人退群
    ListMembers Capability // 查询群成员
}
```

### 为什么没有“混排”能力

混排就是有序的 `[]Segment`。宿主始终把完整分段交给适配器，由适配器决定合成一条
还是拆成多条；宿主不替它拆分，也不要求它支持“一次调用发送多段”。这样“混排”
不会变成又一项需要协商的能力，而是模型的基本形态。

### 字段语义

| 字段 | 含义 |
|---|---|
| `Send.Text` | 纯文本 |
| `Send.Mention` | 文本中 @ 成员 |
| `Send.Reply` | 引用回复 |
| `Send.Image/File/Voice/Video` | 对应媒体段 |
| `Send.PassThrough` | 接受平台特有格式的透传内容 |
| `Receive.Text` | 能产生文本段 |
| `Receive.Image/File/Voice/Video` | 能产生对应媒体段 |
| `Receive.Quote` | 能填写 `Message.ReplyTo` / `QuotedBot` |
| `Receive.Mention` | 能填写 `Message.Mentions` / `MentionedBot` |
| `Session.RecallOwn` | 能撤回自己发送的消息 |
| `Manage.Invite/Remove` | 拉人入群 / 踢人 |
| `Manage.Mute/Unmute` | 单个或批量禁言 / 解除禁言 |
| `Manage.MuteAll/UnmuteAll` | 全员禁言 / 解除 |
| `Manage.Announce` | 修改群公告 |
| `Manage.SetAdmin/RemoveAdmin` | 设置 / 取消群管理员 |
| `Manage.Rename` | 修改群名 |
| `Manage.Leave` | 机器人主动退群 |
| `Manage.ListMembers` | 查询群成员列表 |

### 群管理不做成一个大开关

平台差异按操作分布，不是按“群管理”整体分布。典型例子是微信：Core 提供邀请、
移除、公告、管理员、群名、退群和成员查询，但**没有任何禁言接口**。因此每个操作
都是独立能力位，适配器只声明自己真的能做的那几项；不支持的留
`unsupported`（或不注册），宿主据此拒绝请求，而不是到了执行时才报错。

管理请求与消息发送分开建模：

```go
type ManageAction string // invite | remove | mute | unmute | mute_all | ...

type ManageRequest struct {
    Target   Conversation
    Action   ManageAction
    Members  []string // 平台成员 ID
    Text     string   // 公告、群名
    Duration int      // 禁言秒数，0 = 永久
    Reason   string
}

type ManageResult struct {
    Affected []string
    Members  []GroupMember // 仅 list_members
}
```

所有管理操作只接受群聊目标。宿主的权限校验分三层，能力矩阵只负责“平台/适配器
支持不支持”：

1. 宿主角色（owner / admin / 本群群管理员）决定谁可以发起；
2. 平台角色（群主 / 管理员）由平台在执行时最终判定，`RequiresPlatformRole`
   只用于提示；
3. 所有管理操作必须写审计（操作者、渠道、群、成员、动作、结果）。

## 2. 能力约束

```go
type Capability struct {
    Support     Support      // supported | conditional | unsupported
    Reason      string       // 面向人的说明
    Constraints *Constraints // 机器可读限制
}

type Constraints struct {
    MaxBytes             int64    // 单个媒体上限
    MaxDuration          int      // 语音/视频秒数，或禁言秒数
    MaxSegments          int      // 单次出站最多分段数
    MaxTargets           int      // 单次群管理操作的成员上限
    ChatTypes            []string // private | group
    MediaSources         []string // url | blob
    Formats              []string // MIME 或透传格式名
    RequiresPublicURL    bool
    RequiresPlatformRole string // owner | admin | owner_or_admin（提示用）
}
```

规则：

- `conditional` 必须带至少一项约束；否则清单校验失败。
- `supported` 也可以带约束，表示硬上限（例如“支持图片，但单张不超过 10 MiB”）。
- `unsupported` 只允许 `Reason`，不允许约束。
- 未声明（空 `Support`）等同于 `unsupported`：适配器只写自己能做的能力，
  不必为每个不支持的操作补一条声明。
- 未知的 `Support` 值直接拒绝。
- 宿主校验出站时逐项读取约束；`Reason` 只用于错误提示和面板展示。

这样 `conditional` 不再是一句给人看的文案，而是宿主可以执行的规则。

## 3. 媒体

```go
type MediaSource string

const (
    MediaURL  MediaSource = "url"
    MediaBlob MediaSource = "blob"
)

type Media struct {
    Source    MediaSource
    URL       string // Source == url
    BlobID    string // Source == blob
    Name      string
    MIME      string
    Size      int64
    Duration  int // 秒
    Width     int
    Height    int
    Thumbnail *Media
}
```

校验：

- `Source` 必须二选一；`url` 要求公网 HTTP(S)、禁止凭据；`blob` 必须存在且未过期。
- `Size` 在 `blob` 来源下必须与实际字节数一致；`url` 来源下尽力校验。
- `Thumbnail` 允许同样的两种来源，深度限制为 1。

### 3.1 Blob 中转

适配器和宿主之间不直接互相拨号，原始文件通过会话内的 blob 端点中转：

| 方法 | 路径 | 用途 |
|---|---|---|
| POST | `/v1/sessions/{id}/blobs` | 适配器上传原始文件，返回 `blobId`、`expiresAt` |
| GET | `/v1/sessions/{id}/blobs/{blobId}` | 适配器下载宿主提供的原始文件 |

- 上传使用 `application/octet-stream`，文件名和 MIME 放在 `X-Relaybot-Name` /
  `X-Relaybot-MIME` 头里，避免 multipart 解析。
- 整文件单次上传/下载，不支持 `Range`、断点续传或分片；超过大小上限返回 `413`。
- 默认 TTL 15 分钟；命令结果返回或过期后清理。
- 入站消息落库时，宿主把 blob 复制进永久媒体目录；blob 只是暂存区。
- 出站媒体由宿主先写入暂存区，再把 `blobId` 放进命令帧；适配器在 TTL 内拉取。

## 4. 消息与出站

### 4.1 统一分段

```go
type Segment struct {
    Type  SegmentType // text | image | file | voice | video
    Text  string      // Type == text
    Media *Media      // 其他类型
}

type Message struct {
    Ref          MessageRef
    Segments     []Segment
    Mentions     []Actor
    MentionedBot bool
    QuotedBot    bool
    ReplyTo      *MessageRef
    Passthrough  *Passthrough // 平台特有入站内容，宿主不解释
}

type Outbound struct {
    Target         Conversation
    Segments       []Segment
    Mentions       []string
    ReplyTo        *MessageRef
    Passthrough    *Passthrough // 与 Segments 互斥
    IdempotencyKey string
    RestoreData    json.RawMessage
}
```

- 删除 `Message.Text` 和 `Outbound.Text/Parts`，文本就是单个 `text` 段。用
  `channel.TextSegments("...")` 之类的构造函数减少调用方样板代码。
- 分段顺序就是发送/展示顺序；图文视频混排直接表达为多个段。
- 入站媒体不再依赖 `NativeMessage`：适配器把可用的媒体解析成 `Segment{Media}`，
  无法解析的平台结构放 `Passthrough`。适配器迁出后 `NativeMessage` 删除。

### 4.2 出站语义

- 适配器可以把多个段合成一条消息，也可以内部拆成多条；宿主只提交一次，只收一次
  逻辑回执。
- `Mentions` 可以和任意分段组合，要求群聊且至少有一个文本段；具体 @ 落在哪个文本段
  由适配器决定。v1 仍保留 `ReplyTo` 与 `Mentions` 互斥。
- `ReplyTo` 允许与任意分段组合；如果平台只能引用文本，由能力约束
  `Reply.Constraints.MaxSegments = 1` 表达。
- `Passthrough` 与 `Segments/Mentions/ReplyTo` 互斥（v1）。

### 4.3 回执

```go
type Receipt struct {
    Messages    []MessageRef // 按平台发送顺序；第一个是主消息
    SentAt      time.Time
    Outcome     Outcome
    RestoreData json.RawMessage
}
```

- 适配器拆成多条时，`Messages` 全部返回；宿主用第一个作为引用/回复目标。
- **宿主保存全部平台消息。** 每条 `MessageRef` 单独落库，用发送分组 ID 关联；
  主消息标记为第一项。适配器是否另外保存，由适配器自己决定。

## 5. 出站透传

```go
type Passthrough struct {
    Format string          // 适配器命名空间，例如 wechat.appmsg
    Data   json.RawMessage // 适配器定义的完整结构
}
```

规则：

- 只有 `Send.PassThrough` 可用时才允许；`Constraints.Formats` 列出允许的格式。
- 宿主限制透传体大小（默认 64 KiB），只记录 `Format`，不记录内容。
- 宿主不解析、不重写、不补全 `Data`；适配器负责校验和平台映射。
- 透传失败按普通发送错误返回，不降级成文本。
- 入站平台特有内容用 `Message.Passthrough` 上报，格式名同样由适配器命名空间管理；
  入站透传不需要在清单里声明，宿主按不透明内容存储和展示，不参与业务判断。

## 6. 账户状态

登录/登出完全在适配器内部完成，宿主不提供登录接口。适配器通过 `account.status`
事件上报：

```go
type AccountState string

const (
    AccountOnline    AccountState = "online"
    AccountOffline   AccountState = "offline"
    AccountLoggedOut AccountState = "logged_out"
    AccountExpired   AccountState = "expired"
)

type AccountStatus struct {
    Account Account
    State   AccountState
    Reason  string
    Since   time.Time
}
```

- 事件类型固定为 `account.status`，载荷放在 `Event.Account`。
- 宿主用它更新渠道可用性、`/readyz` 和面板展示；不主动触发登录。
- 扫码、验证码等交互属于适配器的设置页或外部流程，宿主不代理。

适配器在清单里声明会发送的事件：

```json
"events": ["message.created", "message.recalled", "account.status"]
```

宿主只接受声明过的事件类型；未声明的丢弃并记录警告。

## 7. 注册清单示例

```json
{
  "protocol": "relaybot.ext/v1",
  "kind": "adapter",
  "id": "wechat",
  "version": "1.0.0",
  "channels": [{ "id": "wechat:default", "name": "微信（默认账号）" }],
  "events": ["message.created", "message.recalled", "account.status"],
  "capabilities": {
    "send": {
      "text": { "support": "supported" },
      "mention": {
        "support": "conditional",
        "constraints": { "chatTypes": ["group"] }
      },
      "reply": {
        "support": "conditional",
        "constraints": { "maxSegments": 1 }
      },
      "image": {
        "support": "conditional",
        "constraints": { "maxBytes": 10485760, "mediaSources": ["url", "blob"] }
      },
      "file": {
        "support": "conditional",
        "constraints": { "maxBytes": 104857600, "mediaSources": ["url", "blob"] }
      },
      "voice": {
        "support": "conditional",
        "constraints": { "maxDuration": 60, "mediaSources": ["url", "blob"] }
      },
      "video": {
        "support": "conditional",
        "constraints": { "maxBytes": 104857600, "maxDuration": 600 }
      },
      "passThrough": {
        "support": "conditional",
        "constraints": { "formats": ["wechat.appmsg", "wechat.miniprogram"] }
      }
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
      "invite": {
        "support": "conditional",
        "constraints": { "chatTypes": ["group"], "requiresPlatformRole": "owner_or_admin" }
      },
      "remove": {
        "support": "conditional",
        "constraints": { "chatTypes": ["group"], "requiresPlatformRole": "owner_or_admin" }
      },
      "mute": { "support": "unsupported", "reason": "微信没有禁言接口" },
      "unmute": { "support": "unsupported", "reason": "微信没有禁言接口" },
      "muteAll": { "support": "unsupported", "reason": "微信没有禁言接口" },
      "unmuteAll": { "support": "unsupported", "reason": "微信没有禁言接口" },
      "announce": {
        "support": "conditional",
        "constraints": { "chatTypes": ["group"], "requiresPlatformRole": "owner_or_admin" }
      },
      "setAdmin": {
        "support": "conditional",
        "constraints": { "chatTypes": ["group"], "requiresPlatformRole": "owner" }
      },
      "removeAdmin": {
        "support": "conditional",
        "constraints": { "chatTypes": ["group"], "requiresPlatformRole": "owner" }
      },
      "rename": {
        "support": "conditional",
        "constraints": { "chatTypes": ["group"], "requiresPlatformRole": "owner_or_admin" }
      },
      "leave": { "support": "supported" },
      "listMembers": { "support": "supported" }
    }
  }
}
```

## 8. 宿主校验顺序

1. 渠道存在、目标属于该渠道。
2. 透传互斥检查；格式在 `Send.PassThrough.Constraints.Formats` 内。
3. 每个分段的类型在对应 `Send.*` 能力内。
4. `Support` 为 `unsupported` 直接拒绝；`conditional` 必须满足约束。
5. 媒体来源在 `MediaSources` 内；大小/时长在限制内。
6. `Mentions` 要求群聊且至少一个文本段，并与 `ReplyTo` 互斥；`ReplyTo` 按约束检查
   `MaxSegments`。
7. 群管理只接受群聊目标；按操作的 `Support`、`MaxTargets` 和必填参数校验，
   成员 ID 和文本不能为空。
8. 所有错误都带能力名和原因，便于面板和日志定位。

## 9. 迁移顺序

1. **模型**：改 `channel` 包（Capabilities、Segment、Media、Outbound、Receipt、
   AccountStatus），提供文本/媒体构造函数。
2. **校验**：重写 `channelhub` 的出站校验，按新能力矩阵和约束执行。
3. **协议**：更新 `channel/protocol` 的 manifest、事件、出站、回执映射和测试。
4. **宿主内部**：engine、store、web 适配 `Segments`、多消息回执和账户状态。
5. **微信适配器**：在进程内先完成映射；随后整体迁出时直接使用协议类型。
6. **清理**：删除 `NativeMessage`、`Message.Text`、`Outbound.Text/Parts` 和
   `MediaInput`，统一为 `Media`。

## 10. 已确认的边界

- 宿主保存全部平台消息；适配器是否存储不做要求。
- `Mentions` 与混排组合可用。
- Blob 整文件传输，不支持断点续传。
- 入站透传不声明格式，宿主按不透明内容处理。
