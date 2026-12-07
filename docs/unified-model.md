# 统一模型 v2：能力、消息与媒体

> 状态：设计确认稿。协议尚未发布，以下改动按“一次性改到位”处理，不保留兼容层。
> 协议帧和注册见 `docs/extension-protocol.md`；宿主的唤醒、触发、观察者和宿主服务
> 见 `docs/host-architecture.md`。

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

### 0.1 宿主 v1 追加决策

- **所有渠道统一作用域。** 宿主拥有的每个身份都是 `<channelId>/<nativeId>`；
  适配器只上报原生 ID，不加前缀。不保留历史兼容例外，历史数据由管理员清洗。
- **适配器上报机器人账号。** 清单的每个渠道带 `account { id, name }`，宿主用
  这个 ID 判断句首 @ 和引用机器人。
- **mentions 有序。** 适配器把平台 @ 语法归一化成有序 `Mentions`；宿主不解析
  平台格式。
- **引用是完整对象。** `Quote` 带 `ref`、`sender` 和 `segments`，不是两个布尔值。
  引用媒体合计不超过 4 MiB（v1 固定，不可配置）时内联，超过时只给 blob 引用。
- **当前消息媒体只给占位符。** 插件需要内容时调用 `media.read`。
- **分发元数据只有 `triggered_plugin`。** 触发器名称、args 和错误只写日志。
- **v1 插件可订阅 `message.created` 和 `message.recalled`。**
  `account.status` 是宿主内部事件。
- **唤醒和引用判断由宿主派生。** 宿主根据机器人账号、`Mentions` 顺序和
  `Quote.Sender` 判断，不依赖入站布尔字段。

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
    VoiceDelivery string // text | file；缺省按 file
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
| `Receive.Quote` | 能上报完整的 `Message.Quote`（被引用消息的发送者、正文和媒体） |
| `Receive.Mention` | 能上报有序的 `Message.Mentions` |
| `Receive.VoiceDelivery` | 语音交付方式：`text` 由平台侧转写成文本，`file` 上传原音频到 blob（缺省） |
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
    Duration  int    // 秒；视频出站使用
    DurationMs int   // 毫秒；voice 段专用
    Encoding  string // silk | amr | spx | mp3 | wav | other
    Format    string // 适配器原始数字码
    Width     int
    Height    int
    Thumbnail *Media
    Data      []byte // 仅引用消息媒体在 4 MiB 内时由宿主内联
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

type Quote struct {
    Ref      MessageRef
    Sender   Actor
    Segments []Segment
}

type Message struct {
    Ref         MessageRef
    Segments    []Segment
    Mentions    []Actor
    Quote       *Quote
    ReplyTo     *MessageRef
    Passthrough *Passthrough // 平台特有入站内容，宿主不解释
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
- 入站媒体不依赖平台原始结构：适配器把可用的媒体解析成 `Segment{Media}`，
  无法解析的平台结构放 `Passthrough`。`NativeMessage` 已删除。
- 宿主用渠道机器人账号、`Mentions[0]` 和 `Quote.Sender` 派生唤醒与引用判断；
  入站模型不携带布尔标记。

### 4.2 身份作用域

适配器上报和接收的 `conversation.id`、`sender.id`、`mentions[].id`、
`quote.sender.id`、`quote.ref.id` 始终是平台原生 ID。宿主在内部统一加
`<channelId>/` 前缀，用于消息存储、通讯录、权限、插件请求和审计；回给适配器的
目标、mentions、引用再去掉前缀。该规则对所有渠道生效，没有旧数据例外。适配器
不作用域化，也不要自己加前缀。

### 4.3 提及与唤醒

`Mentions` 是按正文出现顺序排列的 `[]Actor`。适配器必须把平台特有的 @ 语法
归一化成这个列表，不保留平台原始结构。

宿主的唤醒判定只使用：

- 正文第一个非空白 token 是否以 `@` 开头；
- `Mentions[0].ID` 是否等于该渠道的机器人 ID；
- `Quote.Sender.ID` 是否等于机器人 ID；
- 发送者是否是该渠道的所有者。

句首 @ 命中机器人时，宿主剥离正文第一个 `@...` token 和 `Mentions[0]`，形成
分发视图；后续出现的机器人 mention 保留为参数。其他位置的 @ 不唤醒。

### 4.4 引用

`Quote` 是完整对象，不是两个布尔值：

- `Ref`：被引用消息的引用；
- `Sender`：被引用消息的发送者；
- `Segments`：被引用消息的有序分段。

观察者和触发器插件都收到完整 `Quote`。引用消息的媒体合计不超过 4 MiB（v1
固定，不可配置）时内联；超过时只给 blob 引用。当前消息的媒体始终只给 blob
占位符。

### 4.5 分发元数据

宿主只在消息上持久化 `triggered_plugin`，表示这条消息触发了哪个插件（为空表示
没有命中触发器）。触发器名称、args、匹配耗时和错误只写日志。观察者通过事件收到
`triggered_plugin`，用于判断是否已经被其他插件处理。

### 4.6 出站语义

- 适配器可以把多个段合成一条消息，也可以内部拆成多条；宿主只提交一次，只收一次
  逻辑回执。
- `Mentions` 可以和任意分段组合，要求群聊且至少有一个文本段；具体 @ 落在哪个文本段
  由适配器决定。v1 仍保留 `ReplyTo` 与 `Mentions` 互斥。
- `ReplyTo` 允许与任意分段组合；如果平台只能引用文本，由能力约束
  `Reply.Constraints.MaxSegments = 1` 表达。
- `Passthrough` 与 `Segments/Mentions/ReplyTo` 互斥（v1）。

### 4.7 回执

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
- 每条 `MessageRef.RestoreData` 随对应消息一并落库，只用于后续 `message.recall`
  等适配器操作；插件和历史查询看不到它。

### 4.8 撤回

平台撤回由适配器上报 `message.recalled`，载荷是独立对象：

```go
type RecallNotice struct {
    Message  MessageRef
    Sender   Actor
    Operator Actor
    Reason   string
}
```

- `Message.ID` 必填，且属于事件所在渠道。
- 宿主按 `channelId + Message.ID` 找到落库消息，写入 `recalled`、`recalledAt`、
  `recalledBy`、`recallReason`。
- **正文和媒体保留**，不删除、不覆盖；历史查询返回原文并附带撤回状态。
- 重复撤回幂等；撤回事件先于消息入库时先记录待处理撤回，消息落库后补标记。
- 只有订阅 `message.recalled` 的插件收到通知；通知不含正文和 segments。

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

宿主只接受声明过的事件类型；未声明的丢弃并记录警告。`account.status` 只用于
宿主内部状态，不投递给插件；v1 插件可订阅的事件是 `message.created` 和
`message.recalled`。

## 7. 注册清单示例

```json
{
  "protocol": "relaybot.ext/v1",
  "kind": "adapter",
  "id": "wechat",
  "version": "1.0.0",
  "channels": [{
    "id": "wechat:default",
    "name": "微信（默认账号）",
    "account": { "id": "wxid_bot", "name": "机器人" }
  }],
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

## 9. 实现状态

模型 v2 的能力矩阵、分段、媒体和账户状态已经实现。宿主 v1 追加的
“统一作用域、机器人账号、mentions 顺序、完整 Quote、`triggered_plugin`”仍是
设计项，实施顺序见 `docs/host-architecture.md` 第 12 节。实施时一次性改到位，
不保留旧数据兼容层。

## 10. 已确认的边界

- 宿主保存全部平台消息；适配器是否存储不做要求。
- `Mentions` 与混排组合可用。
- Blob 整文件传输，不支持断点续传。
- 入站透传不声明格式，宿主按不透明内容处理。
