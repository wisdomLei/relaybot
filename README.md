# RelayBot

RelayBot 是一个多渠道 IM 机器人框架。宿主负责管理渠道适配器、消费平台事件、
持久化消息、维护账户与媒体状态，并提供同源管理面板。宿主本身与平台无关，可以在
Windows、macOS 和 Linux 上运行；每个平台由一个适配器接入，微信是第一个适配器。

当前接入的第一个平台是微信（通过 Golem Core）。微信适配器已经整体迁到
`relaybot-adapters` 仓库，作为独立进程通过扩展协议接入；宿主只依赖 `channel`
包里的统一模型，因此后续接入其他 IM 时不需要改存储、媒体和扩展协议。

业务插件**不在宿主里**。宿主没有模型调用，也没有旧进程内插件栈；会话插件作为
独立进程按扩展协议接入。宿主只保留渠道注册表、统一消息模型、blob 媒体目录、
会话插件运行时和扩展会话协议。

Golem Core 是微信适配器进程的子进程；宿主不管理 Core，启动后也没有任何内置渠道。

> 本文描述当前代码状态。宿主 v1 架构（统一 `channelId` 作用域、唤醒/触发/
> 观察者、宿主服务、`/bot`）见 `docs/host-architecture.md`；实现状态和仍未实现
> 的细节以该文档为准。

## 仓库布局

代码拆成三个平级仓库：

- **宿主仓库（本仓库）**：统一渠道模型、引擎、存储、扩展协议、管理面板。
- **适配器仓库**：平台适配器，通过扩展协议以独立进程接入宿主。
- **插件仓库**：业务插件，同样以独立进程接入。

本地联调时可以把三个仓库放进同一个父目录，用 `go.work` 组成一个 Go workspace。
父目录、可执行文件、数据目录和日志都只属于本机开发环境，不随任何仓库分发。

依赖方向只有一个：适配器和插件依赖宿主的公开包（`channel`、`channel/protocol`、
`channel/extension`），绝不 import 宿主的 `internal/...`。宿主不依赖适配器仓库，
也不依赖插件仓库。

## 设计原则

- **平台细节止步于适配器。** 只有适配器知道 Golem、微信 CDN、原生消息 ID 和登录态。
- **业务层只面向统一模型。** engine、store、面板只看到 `ChannelID`、`Conversation`、
  `Actor`、`Message`、`Outbound` 和 `Receipt`。
- **宿主静默运行。** 没有适配器上报时宿主不宣告任何渠道不可用，也不阻塞启动。
- **媒体归宿主。** 适配器把字节写入宿主 blob 暂存区，消息落库前提升为永久媒体。

## 架构

```text
浏览器 / 反向代理（HTTPS）
        │  反向代理到回环地址
        ▼
127.0.0.1:8090  RelayBot.exe --mode=host
        ├── 管理面板、/healthz、/readyz、/api/status
        ├── 扩展协议入口  /v1  （与面板同一端口）
        ├── 消息引擎：事件 → 去重 → 媒体提升 → 入库
        ├── ChannelHub：按 ChannelID 分发出站、统一校验
        │     └── 适配器独立进程（由 runner 或管理员启动）
        │           └── 平台私有运行时，例如 Golem Core（仅回环）
        ├── SQLite  data/relaybot.db
        ├── 媒体目录  data/media（blob 暂存与永久媒体）
        └── 本机 runner  127.0.0.1:8791（RelayBot.exe --mode=runner，仅回环）
              ├── data/packages/plugins/<id>/<version>/ 下的插件进程或脚本
              └── data/packages/adapters/<id>/<version>/ 下的适配器进程
```

消息路径：

1. 适配器把平台消息翻译成 `channel.Event`，经
   `POST /v1/sessions/{id}/events` 交给 engine。
2. engine 去重、提升暂存 blob、持久化消息，并更新会话与联系人缓存。
3. engine 按渠道路由规则判断唤醒，命中唯一触发器后写入 `triggered_plugin`，再把
   分发视图投递给触发插件和所有 `message.created` 观察者。
4. 插件通过宿主服务发消息时，`ChannelHub` 校验能力矩阵后交给对应适配器发送；
   插件也可以在 `invoke` 结果里返回 `payload.reply`，由宿主同一路径发送。

## 目录

```text
relaybot\
  cmd\relaybot\              唯一用户可见入口：桌面壳 / --mode=host / --mode=runner
  cmd\relaybot-desktop\      桌面壳的独立开发入口（release 不单独分发）
  cmd\relaybot-plugin-runner\ runner 的兼容入口（等价于 --mode=runner）
  internal\app\              host/runner 组装根、runtime.json、优雅关闭
  internal\desktop\          Windows 托盘壳、首次初始化、进程监督
  channel\                   平台无关的统一模型、能力矩阵、blob 与扩展协议类型
  channel\protocol\          扩展协议清单、帧与错误映射
  channel\extension\         适配器侧的扩展协议客户端
  internal\channelhub\       渠道注册表：出站校验与分发
  internal\channelstatus\    适配器账户状态注册表
  internal\engine\           事件消费、媒体提升、入库、身份隔离
  internal\domain\           持久化类型
  internal\store\            SQLite 读写（消息、会话、联系人、审计、错误）
  internal\blobstore\        媒体目录：暂存 blob、永久 blob 与过期清理
  internal\extserver\        扩展协议服务端（HTTP + SSE + blob 中转）
  internal\pluginruntime\    插件会话、宿主服务、安装/卸载、权限与范围
  internal\pluginpkg\        插件包校验与解包（不执行）
  internal\scriptplugin\     JS 脚本插件运行时（goja，T0 后启用）
  internal\pluginrunner\     宿主侧 runner 客户端与 runner 侧进程监督
  internal\jsonschema\       工具参数与设置 schema 的 JSON Schema 子集校验
  internal\web\              管理面板（页面、API、模板、前端资源）
  internal\config|logging|process|security\   基础设施
  docs\host-architecture.md  宿主 v1：身份、唤醒、触发、宿主服务、权限
  docs\extension-protocol.md 扩展注册协议
  docs\unified-model.md      统一模型 v2：能力、消息、媒体、身份
  docs\plugin-contract.md    插件契约（宿主侧 v1）
  docs\platform-boundaries.md 平台层与适配器边界
  dist-release\              发行构建产物（本地生成，不入库）
```

仓库里的 `scripts\` 只放发布构建脚本：`build-release.ps1` 与 `scripts/linux/`
下的安装脚本和 systemd unit，上面「构建」一节的发行构建命令直接使用它们。本机
调试脚本和部署描述不入库。Golem Core 的接口文档不随仓库分发，以官方文档为准：
<https://golem.apifox.cn>。

微信侧的全部实现（Core 客户端、Core 进程管理、媒体解析、名称补全、扫码页）
位于 `relaybot-adapters` 仓库的 `wechat/`。宿主通用代码不 import 任何适配器；
新增平台时在适配器仓库添加一个独立进程，通过扩展协议注册到宿主。

## 统一渠道模型

### 身份

- `ChannelID`：渠道实例标识，例如 `wechat:default`。同一个人在微信和 QQ 是两个
  不同的 `Actor`，不会互相冒充。
- `Conversation`：会话，包含渠道、会话 ID、私聊/群聊和显示名。
- `MessageRef`：消息引用，包含渠道、平台消息 ID 和适配器私有的 `RestoreData`。
- `Account`：机器人自己的身份。当前由适配器的 `Account` 方法提供；v1 目标是由
  适配器在注册清单的 `channels[].account` 中上报。

### 能力矩阵

模型 v2 的完整定义见 `docs/unified-model.md`。每个适配器通过 `Capabilities()`
声明三组消息能力和一组群管理能力；每项是 `Capability{Support, Reason,
Constraints}`：

| 值 | 含义 |
|---|---|
| `supported` | 稳定可用 |
| `conditional` | 可用但受机器可读的 `Constraints` 限制 |
| `unsupported` | 不可用，宿主拒绝并带上 `Reason` |

| 能力组 | 字段 | 微信适配器 |
|---|---|---|
| `Send` | `Text` / `Reply` | supported |
| `Send` | `Mention` | conditional：仅群聊 |
| `Send` | `Image` | supported：公网 URL 或宿主 blob |
| `Send` | `File` / `Voice` / `Video` | conditional：仅公网 URL |
| `Send` | `PassThrough` | unsupported |
| `Receive` | `Text` / `Quote` / `Mention` | supported |
| `Receive` | `Image` / `Voice` | conditional：Core 可下载时落为宿主 blob |
| `Receive` | `File` / `Video` | unsupported（Core 无稳定下载接口） |
| `Session` | `RecallOwn` | supported |
| `Manage` | `Invite` / `Remove` / `Announce` / `Rename` | conditional：群聊、需群主或管理员 |
| `Manage` | `SetAdmin` / `RemoveAdmin` | conditional：群聊、需群主 |
| `Manage` | `Mute` / `Unmute` / `MuteAll` / `UnmuteAll` | unsupported（微信无禁言接口） |
| `Manage` | `Leave` / `ListMembers` | supported |

约束字段：`MaxBytes`、`MaxDuration`、`MaxSegments`、`MaxTargets`、
`ChatTypes`、`MediaSources`、`Formats`、`RequiresPublicURL`、
`RequiresPlatformRole`。

`ChannelHub.ValidateOutbound` 和 `ValidateManage` 在调用适配器之前统一校验：

- 同时只能提交 `Segments` 或 `Passthrough` 之一；透传格式必须已声明。
- 文本段不能为空；媒体必须带公网 HTTP(S) `url` 或宿主 `blob`，拒绝回环、私网、
  链路本地地址和带凭据的 URL。
- `Mentions` 要求群聊且至少一个文本段，不能与 `ReplyTo` 同时使用。
- 群管理只接受群聊目标；成员、文本等必填参数和 `MaxTargets` 在这里检查。
- 适配器返回的每个 `MessageRef` 必须属于同一个 `ChannelID`，否则视为实现错误。

混排只表达为有序 `Segments`。微信适配器会把每段拆成一条平台消息，回执里列出
全部平台消息；其他适配器可以合成一条，由适配器决定。

### 事件

| 事件 | 状态 |
|---|---|
| `message.created` | 微信适配器已实现，engine 消费该事件；v1 插件可订阅 |
| `message.recalled` | 宿主消费并保留原文，只通知订阅该事件的插件；适配器需上报 |
| `account.status` | 适配器可上报，宿主内部用于渠道状态 |

出站和入站都使用同一套 `Segments` 与 `Media`。适配器负责把平台媒体解析成
`image`/`voice`/`file`/`video` 段；无法下载的平台结构留在适配器私有的
`Passthrough` 中。宿主媒体目录（`data/media`）负责暂存和永久保存 blob：
扩展适配器上传的临时 blob 会在消息入库前被提升为永久 blob，出站时适配器通过同一
blob 接口读取字节。

### 接入新平台需要重新编译宿主吗

**不需要。** 所有适配器都是独立进程，向宿主的 `/v1/register` 注册，用
`POST /v1/sessions/{id}/events` 提交统一事件，用 SSE 接收出站命令。宿主启动后
没有任何内置渠道。

新增平台时的工作量集中在适配器仓库：

1. 在 `relaybot-adapters` 新建 `<platform>/`，实现 `Sender`
   （`ID`/`Capabilities`/`Send`）和事件翻译；引用回复、撤回和群管理
   （`channel.Manager`）是可选接口，能力矩阵里如实声明即可。
2. 在 `cmd/` 下提供进程入口，构造 `protocol.Manifest` 并用
   `extension.Client.Register` 注册；入站媒体用 `session.UploadBlob`，出站媒体用
   `session.DownloadBlob`。`BaseURL` 指向宿主面板端口即可，扩展协议在 `/v1/` 下。
3. 如果要接入宿主的统一登录入口，清单里声明 `channels[].login.methods`，并处理
   `login.start` / `login.submit` / `login.cancel` 三个命令，回 `login.qr` /
   `login.status`。协议细节见 `docs/extension-protocol.md`。
4. 如果该平台有新的发送形式，扩展 `channel.Capabilities` 与 Hub 校验，而不是在
   engine 里写平台分支。

宿主本身只保留 `channel` 统一模型和渠道注册表；没有 Golem Core 的机器也能正常
启动，只是没有微信渠道，直到适配器进程注册。

## 构建

开发构建（当前平台）：

```powershell
go build ./cmd/relaybot
```

发行构建（Windows zip + Linux tarball + SHA256SUMS）：

```powershell
pwsh -NoProfile -File .\scripts\build-release.ps1 -Version 1.0.0
```

发行物只有一个用户可见的可执行文件：Windows 为 `RelayBot.exe`，Linux 为
`relaybot`。同一个二进制有三种模式：

- 不带参数：Windows 进入托盘壳；其他平台前台运行 host；
- `--mode=host`：宿主核心；
- `--mode=runner`：本机 runner，托管插件和适配器包。

Windows 壳用同一个 exe 启动 host 和 runner 子进程，因此文件系统里只有一个 exe、
托盘只有一个图标。适配器、插件和平台私有运行时都不进入核心 release；它们作为
独立包由面板安装到 `data/packages/`。构建使用 `CGO_ENABLED=0`，不包含 Golem Core。

## 本地运行

Windows 直接双击 `RelayBot.exe`。首次运行会弹出初始化页面，选择数据目录
（默认 exe 同目录 `data`）和端口（默认 8090，可自动选空闲端口），再设置管理员密码。
之后可通过托盘打开面板、数据目录、日志、设置端口、重启或退出。

无桌面环境时直接启动 host：

```powershell
.\RelayBot.exe --mode=host
```

- 默认监听 `127.0.0.1:8090`；地址必须是回环地址，否则拒绝启动。
- 首次运行创建 `<data>/setup-token.txt` 和 `data/runtime.json`。日志会打印
  `/setup` 地址和令牌文件路径，但不会打印令牌本身。
- 打开 `/setup`，填入令牌并设置管理员密码（至少 10 位）；完成后令牌文件删除。
- 宿主不启动 Golem Core，也没有内置渠道：面板、扩展协议和数据库正常启动，
  `/readyz` 在还没有适配器注册时也不报故障。
- 微信登录在适配器进程内完成。适配器设置 `RELAYBOT_CONSOLE_LISTEN` 后，在
  **运行适配器的机器**上打开该回环地址扫码；二维码不会经由隧道或远程浏览器代扫。
  Core 许可证由适配器进程第一次启动 Core 时按登录账号拉取。

健康检查：

| 路径 | 说明 |
| --- | --- |
| `/healthz` | 进程存活，固定返回 200，供反向代理或监控使用 |
| `/readyz` | 检查数据库，异常时返回 503；同时返回渠道快照 |
| `/api/status` | 需要登录；返回宿主状态、适配器进程与渠道、在线插件及计数。在线条目的 `installed`/`managed` 和面板一样由安装记录合并得出，不是只看进程由谁拉起 |

## 环境变量

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `RELAYBOT_CONFIG` | `<根目录>/relaybot.json` | 配置文件位置；`--config` 优先于它 |
| `RELAYBOT_LISTEN` | `127.0.0.1:8090` | 面板与扩展协议共用的监听地址；`auto` 表示扫描 8090–8199；默认必须是回环地址 |
| `RELAYBOT_BIND_LAN` | 空 | 设为 `1` 后允许 `RELAYBOT_LISTEN` 绑定内网或组网地址（Tailscale 等）；此时面板登录页和扩展引导令牌对网络可达 |
| `RELAYBOT_DATA_DIR` | `<根目录>/data` | 数据目录（数据库、令牌、媒体、包） |
| `RELAYBOT_PUBLIC_URL` | 空 | 反向代理后的外部地址；设置后会话 Cookie 使用 `Secure` |
| `RELAYBOT_EXT_LISTEN` | 空 | 可选；额外再开一个只服务扩展协议的监听地址，一般不需要 |
| `RELAYBOT_EXT_ALLOWLIST` | 空 | 允许非回环注册的扩展来源，逗号分隔；空表示只接受回环 |
| `RELAYBOT_LOG_DIR` | `<根目录>/logs` | 日志目录覆盖，由部署环境注入 |
| `RELAYBOT_SHUTDOWN_TOKEN` | 空 | 桌面壳用于调用 `POST /internal/shutdown`；空表示关闭该端点 |
| `RELAYBOT_PLUGIN_RUNNER_URL` | 空 | 本机 runner 的回环地址；空表示不托管包 |
| `RELAYBOT_PLUGIN_RUNNER_TOKEN` | 空 | 与 runner 的 `RELAYBOT_RUNNER_TOKEN` 相同 |
| `RELAYBOT_SEQUENCE_WINDOW_MS` | `200` | 同一会话内乱序事件的重排窗口（毫秒），取值 0–500；非法值回退 200 |

runner 侧：

| 变量 | 说明 |
| --- | --- |
| `RELAYBOT_RUNNER_LISTEN` | runner 回环监听地址，默认 `127.0.0.1:8791` |
| `RELAYBOT_RUNNER_TOKEN` | 必填，与宿主 `RELAYBOT_PLUGIN_RUNNER_TOKEN` 相同 |
| `RELAYBOT_PACKAGE_ROOT` | 包根，默认 `data/packages`；插件/适配器都在其下 |
| `RELAYBOT_RUNNER_DATA_DIR` | 插件私有数据根，默认 `data/plugins` |
| `RELAYBOT_RUNNER_LOG_DIR` | runner 日志目录，默认 `logs/plugins` |

配置文件 `relaybot.json` 支持 `data_dir`、`listen`、`log_dir`、
`sequence_window_ms`；优先级为环境变量 > 配置文件 > 默认值，相对路径按配置文件
所在目录解析。`sequence_window_ms` 取 0–500，0 表示不等待、按到达顺序立即处理，
超出范围或类型不对时回退默认 200。安装根判定：当前目录有 `go.mod` 时用当前目录
（源码运行），否则用可执行文件所在目录。

## 管理面板

管理面板使用左侧导航，分为“运行（总览/消息）”“扩展（适配器/插件）”“管理（访问
控制/审计）”和“诊断（数据/日志）”；窄屏时导航折叠为顶部横向栏。右下角的 `log` 按钮
随时打开终端式运行日志浮层。总览、适配器、插件三页每 10 秒轮询 `/api/status`
（页面隐藏时暂停）。

- **总览**：只展示运行状态——宿主版本与运行时长、渠道在线/注册数、插件在线数，
  以及渠道和插件的状态表；不统计消息量。
- **消息**：按渠道、日期、会话、发送者、正文筛选，支持导出 CSV；显示渠道、
  触发插件、引用块、方向、类型、忽略原因和发送结果；带媒体的消息行内显示缩略图、
  文件名、大小和下载链接（`GET /media/{blobId}`），图片点击行内展开大图。
- **适配器**：按适配器进程分组，卡内按渠道展示机器人账号与登录状态，可配置渠道
  主人和触发模式（默认/仅主人/需要唤醒/全部消息）。渠道上报 `login.methods` 时显示
  统一登录入口：扫码显示二维码，账号密码显示表单；宿主只转发，登录会话归适配器。
- **插件**：可展开卡片，展示触发词、观察器、工具、服务页面；可编辑白名单/黑名单
  模式及其会话列表（同时拦截触发器和消息观察）、数据/发送范围、宿主服务授权和插件
  设置。已安装的插件包显示版本、托管/自启状态和进程控制（启动/停止/重启、日志），
  并可在保留、归档或清除插件数据后卸载。
- **插件授权**：插件在清单 `permissions` 里申请宿主服务；新插件注册时面板弹窗让
  管理员逐项决定（默认打开），未决定前插件不投递消息、不能调用宿主服务。之后可在
  插件卡片“宿主服务”区块逐项开关或全部撤销。
- **访问控制**：只读展示渠道默认模式，维护会话级模式覆盖。
- **审计**：最近 200 条只读记录，可按 actor、action、关键字筛选。
- **数据**：只读 SQL 查看器，数据库连接以只读模式打开，不能写入；带常用查询快捷入口。
- **日志**：独立日志页，级别筛选、关键字搜索、加载更早。
- 适配器/插件注册的外部服务页面只在新标签页打开，宿主不嵌入、不代理。
- 侧栏底部（登录页在右上角）有明暗切换，选择保存在浏览器本地；未选择时跟随系统。

### 名称补全

消息 payload 不一定带昵称，消息页在缺失时会显示 wxid / 群 ID。名称补全现在由
微信适配器进程负责：适配器维护本地名称缓存，并在把事件提交给宿主之前用缓存填充
`Event.Conversation.Name` 和 `Event.Sender.Name`；未知名字只加入适配器内的后台
队列，由适配器串行调用 Core：

- `POST /api/contact/detail`：批量取联系人/群名称（备注优先，其次昵称）；
- `GET /api/chatroom/members/{chatroom}`：取群成员昵称和群名片。

这两类接口调用过频会导致账号异常，所以所有调用经过单一后台队列，两次调用至少间隔
30 秒，一次最多 50 个 ID，每轮最多同步一个群的成员。新消息里缺少名字时只会入队，
绝不在消息处理路径上直接请求 Core；该条消息可能只带 ID，后续消息再带上名字。
宿主只按事件里的名字 upsert 会话/联系人，不会主动回溯查询。
**已经入库、当时没有名字的历史消息无法补名。**

## 扩展协议

适配器可以作为一个独立进程接入宿主，不必编译进宿主：

- 固定由扩展进程拨宿主，宿主不拨扩展。
- 一次会话使用一个短期 token；所有帧都是 JSON。
- 注册清单声明渠道、事件和完整能力矩阵。
- 出站命令经 SSE 下发，回执经 HTTP 返回。
- 原始文件通过宿主 blob 端点整文件上传/下载。

完整定义见 `docs/extension-protocol.md`。

## 安全

- 默认只允许回环监听，公网入口只能由反向代理转发到回环地址。微信适配器的
  Core 和本地管理页也各自只绑定回环地址。
- 面板和扩展协议共用一个端口。设置 `RELAYBOT_BIND_LAN=1` 并把
  `RELAYBOT_LISTEN` 指向内网/组网地址后，面板登录页和扩展引导令牌对整个网络
  可达：只在可信内网或 Tailscale ACL 下这样用，不要直接放公网。
- 会话 Cookie：`HttpOnly`、`SameSite=Strict`，配置 `RELAYBOT_PUBLIC_URL` 后加 `Secure`。
- 每个会话独立 CSRF Token；所有写操作校验 CSRF 和同源 Origin。
- 表单页使用 `Referrer-Policy: same-origin`。Chromium 在 `no-referrer` 下会把表单
  POST 的 `Origin` 序列化为 `null`，导致同源校验误判；不要改回 `no-referrer`。
- 登录限速：同一来源 15 分钟内最多 6 次失败。
- 初始化令牌一次性使用，比较使用常量时间；管理员密码最短 10 位。
- 敏感文件（扩展引导令牌、数据库、初始化令牌）通过 Windows ACL 收紧，仅当前用户/
  管理员可读；不记录扩展令牌或完整消息正文到日志。
- 发布包不包含 `data/`、日志、数据库、令牌或临时目录；不要把真实 `data/`
  打进安装包。

## 部署

宿主对运行环境只有两点要求：提供 `/healthz`（存活）和 `/readyz`（就绪），监听地址
默认是回环（`RELAYBOT_BIND_LAN=1` 时可以是内网/组网地址）。HTTPS、反向代理、日志
收集和升级回滚由外部部署方案负责。

Linux 发行包带 `install.sh` 和两个 systemd unit（host/runner），安装到
`/opt/relaybot`，环境变量在 `/etc/relaybot/*.env`。Windows 使用托盘壳管理进程。
两个发行包都带 `LICENSE`、`THIRD_PARTY_NOTICES.md` 和 `licenses/`（每个依赖模块
按 `模块路径@版本` 一份许可文本，构建时从模块缓存抓取）。发布构建脚本随仓库分发
（`scripts\build-release.ps1`）；本机部署脚本和部署描述不入库。

## 测试

```powershell
go build ./...
go vet ./...
go test ./...
```

测试不依赖真实的 Core 或微信账号：宿主测试只用 fake 适配器、引擎和 Hub；存储测试
使用临时 SQLite 文件。适配器仓库的测试同样不连接真实 Core 或微信账号。

## 已知限制与路线图

- **微信适配器已迁出宿主**：适配器、Core 客户端、Core 管理、媒体和名称缓存都在
  `relaybot-adapters`，通过扩展协议以独立进程接入；宿主启动后没有任何内置渠道。
  名称补全使用适配器本地缓存，**历史消息无法回溯补名**；宿主的 v1 扩展协议也
  不支持扩展挂载自定义管理页，扫码页由适配器本机的回环管理页提供。
- **macOS/Linux 仍是实验支持**：Unix 进程身份识别、进程组清理、非 Windows 可执行
  文件校验都已实现，三端交叉编译通过；但还没有在真实 macOS/Linux 机器上跑过完整
  回归和 Core 联调。
- **宿主已提供会话插件运行时，插件本身尚未实现**：旧插件栈（Golem SDK ABI、
  `pluginhost`、`pluginabi`、`router`、`perm`、`hostcmd`、内置插件）已整体删除。
  宿主现在接受 `kind=plugin` 的扩展会话，负责触发器/观察者分发和宿主服务；宿主服务
  由插件在清单 `permissions` 里申请、管理员在面板决定（`/bot pm` 已删除）。第一个
  业务插件仍待按 `docs/plugin-contract.md` 在 `relaybot-plugins` 中实现。
- **脚本插件运行时已可用（T0 后启用）**：`plugin.json` 可声明 `runtime=script`、
  `engine=js`，由 runner 内嵌 goja 执行，不再为每个轻量插件生成 exe。脚本只能调用
  白名单 `ctx` API；网络走 manifest 域名白名单，存储为 runner 本地 JSON。
  WASM 引擎和 `memoryMb` 硬限制尚未实现。
- **唤醒、触发、宿主服务已实现，适配器尚未对齐**：宿主按渠道机器人账号做句首 @
  和引用唤醒，持久化 `triggered_plugin`，并提供 `history.*`、`media.*`、
  `message.send`、`message.recall`、`tools.*`、`channels.list`、`capabilities.get`。
  微信适配器仍需要按新 Quote/account/作用域规则更新。
- **统一登录入口的适配器侧尚未实现**：宿主已能渲染扫码和账号密码表单并转发
  `login.start` / `login.submit` / `login.cancel`，`channel/extension` 客户端也已支持
  这三个登录帧；微信适配器仍需实现对应 handler 并回 `login.qr` / `login.status`。
  登录仍可走适配器自己的回环管理页（`RELAYBOT_CONSOLE_LISTEN`）。
- **微信文件/视频入站尚未下载**：Core 没有稳定的文件/视频下载接口；图片和语音已经
  落为宿主 blob，文件/视频目前只保留可读占位文本。
- **群管理尚未接到宿主命令**：模型、Hub 校验和微信适配器已经实现，但没有宿主命令
  或权限层调用它们。
- 微信侧转发未实现。插件可通过 `message.recall` 撤回自己发出的消息；宿主已能
  消费适配器上报的 `message.recalled`，标记撤回状态并保留原文，只通知订阅该事件
  的插件。微信适配器仍需按协议上报撤回事件。
- 同一数据目录只应运行一个宿主实例。
- 未实现消息定时清理；长期运行需自行关注 `relaybot.db` 体积。
