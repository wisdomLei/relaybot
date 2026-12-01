# RelayBot

RelayBot 是一个多渠道 IM 机器人框架。宿主负责管理渠道适配器、隔离运行插件、
消费平台事件、执行命令/关键词路由，并提供同源管理面板。宿主本身与平台无关，
可以在 Windows、macOS 和 Linux 上运行；目标形态下，每个平台由一个独立适配器
进程接入，微信是第一个适配器。

当前接入的第一个平台是微信（通过 Golem Core）。平台相关内容集中在
`adapters/wechat`，上层业务只依赖 `channel` 包里的统一模型，
因此后续接入其他 IM 时不需要改路由、存储和插件协议。

AI 与记忆**不再是宿主功能**。宿主里没有模型调用、没有人格、没有记忆库；这些能力
将来以插件形式回归，宿主只保留调用插件的通用能力协议。

Core 与插件都是子进程：插件崩溃或重载不会导致宿主或 Core 重启。

## 设计原则

- **平台细节止步于适配器。** 只有适配器知道 Golem、微信 CDN、原生消息 ID 和登录态。
- **业务层只面向统一模型。** engine、router、store、插件协议都只看到
  `ChannelID`、`Conversation`、`Actor`、`Message`、`Outbound` 和 `Receipt`。
- **插件面向能力，不面向平台。** 插件拿到的是统一请求，按渠道能力矩阵决定发送什么。
- **宿主负责降级。** 适配器如实声明能力；不支持的形式由宿主任一层拒绝或降级。

## 架构

```text
浏览器 / 反向代理（HTTPS）
        │  反向代理到回环地址
        ▼
127.0.0.1:8090  relaybot.exe
        ├── 管理面板、/healthz、/readyz、/data
        ├── 消息引擎：事件 → 入库 → 路由（宿主命令 → 插件命令 → 关键字）→ 发送
        ├── ChannelHub：按 ChannelID 分发出站、统一校验
        ├── 微信适配器（可选）
        │     └── Golem Core 子进程  127.0.0.1:18080（仅回环，SSE 推送）
        ├── 扩展适配器入口  RELAYBOT_EXT_LISTEN（可选的独立进程）
        ├── SQLite  data/relaybot.db
        ├── 媒体目录  data/media（blob 暂存与永久媒体）
        └── 插件监管器
              ├── echo.exe（关键字/命令示例）
              └── archive.exe（史官：群聊图片档案）
```

消息路径：

1. 适配器把平台消息翻译成 `channel.Event`，经 `EventSource.Run` 推给 engine。
2. engine 先去重、入库，再按“宿主命令 → 插件斜杠命令 → 关键字”路由。
3. 宿主的 `/relaybot` 命令在插件之前拦截，不需要 @ 机器人，也不受插件策略影响。
4. 回复统一构造成 `channel.Outbound`，由 `ChannelHub` 交给对应渠道的适配器发送，
   发送结果（含平台消息 ID）回写数据库。
5. 其余消息只入库并标记忽略原因，便于在“消息”页排查。

## 目录

```text
relaybot\
  cmd\relaybot\              宿主入口（组装根）
  channel\                   平台无关的统一模型、能力矩阵与 blob 接口
  internal\channelhub\       渠道注册表：出站校验与分发
  internal\engine\           事件消费、入库、路由、发送
  internal\router\           关键词/命令/唤醒匹配（纯函数）
  internal\domain\           持久化与插件协议类型
  internal\store\            SQLite 读写（消息、会话、插件、ACL、审计）
  internal\blobstore\        媒体目录：暂存 blob、永久 blob 与过期清理
  internal\perm\             角色层级与授权
  internal\hostcmd\          宿主 /relaybot 命令
  internal\pluginhost\       插件监管、安装/覆盖/回滚、路由加载
  internal\pluginproc\       单个插件进程的启动与运行
  internal\pluginabi\        平台自有的旧插件 ABI 模型（错误、描述、命令、调用）
  internal\web\              管理面板（页面、API、模板、前端资源）
  internal\config|logging|process|security\   基础设施
  adapters\golemplugin\      旧 Go 插件 ABI 适配器（SDK 客户端、宿主能力）
  adapters\golemplugin\hostcap\    插件侧 SDK 能力的宿主实现
  adapters\wechat\           微信适配器（Golem Core）
  adapters\wechat\core\      Golem Core HTTP 客户端
  adapters\wechat\coremgr\   Core 子进程管理（回环配置、Job Object、重启）
  adapters\wechat\media\     微信媒体 JSON 解析与 CDN 下载
  adapters\wechat\names\     通过 Core 补全群名/昵称
  plugins\echo\              回显插件源码与 plugin.json
  plugins\archive\           史官插件源码与 plugin.json
  third_party\golem-sdk\     Golem SDK 源码（本地补丁，go.mod replace）
  docs\extension-protocol.md 扩展注册协议（设计稿）
  docs\unified-model.md      统一模型 v2：能力、消息、媒体、透传
  dist\                      构建产物（可直接运行）
```

本地 `scripts\` 目录放构建与发布脚本（`build.ps1`、`build.sh`、`Makefile` 和
本地部署描述），已 gitignore，不随仓库分发。Golem Core 的接口文档不随仓库
分发，以官方文档为准：<https://golem.apifox.cn>。

`adapters\wechat` 是微信侧的全部实现（适配器、Core 客户端、Core 管理、媒体、名称补全）。
宿主通用代码不 import 这个目录以外的平台细节；接第二个平台时就新增一个
`adapters\<platform>`。目标形态下每个适配器会编译成独立进程，通过协议注册到宿主。

## 统一渠道模型

### 身份

- `ChannelID`：渠道实例标识，例如 `wechat:default`。同一个人在微信和 QQ 是两个
  不同的 `Actor`，不会互相冒充。
- `Conversation`：发送目标，包含渠道、会话 ID、私聊/群聊和显示名。
- `MessageRef`：消息引用，包含渠道、平台消息 ID 和适配器私有的 `RestoreData`。
- `Account`：机器人自己的身份，由适配器的 `Account` 方法提供。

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
| `message.created` | 微信适配器已实现，engine 目前只消费这一种 |
| `message.recalled` | 模型已定义，暂无适配器发送 |
| `account.status` | 模型已定义，暂无适配器发送 |
| `unknown` | 预留 |

出站和入站都使用同一套 `Segments` 与 `Media`。适配器负责把平台媒体解析成
`image`/`voice`/`file`/`video` 段；无法下载的平台结构留在适配器私有的
`Passthrough` 中。宿主媒体目录（`data/media`）负责暂存和永久保存 blob：
扩展适配器上传的临时 blob 会在消息入库前被提升为永久 blob，出站时适配器通过同一
blob 接口读取字节。

### 接入新平台需要重新编译吗

**需要，重新编译宿主即可；插件不需要重新编译。** 原因是适配器目前是 Go 包，
在 `cmd/relaybot/main.go` 里编译期装配：

```go
wechatAdapter := wechat.New(coreManager.Client(), coreManager)
hub, _ := channelhub.New(wechatAdapter)
messageEngine.SetChannelHub(wechatAdapter.ID(), hub, wechatAdapter)
messageEngine.SetAccountProvider(wechatAdapter)
messageEngine.SetEventSource(wechatAdapter)
```

新增平台时的工作量集中在三处：

1. 新建 `adapters/<platform>`，实现 `Sender`（`ID`/`Capabilities`/`Send`）
   和 `EventSource`（`Run`），通常还要实现 `Account`；引用回复、撤回和群管理
   （`channel.Manager`）是可选接口，能力矩阵里如实声明即可。
2. 在 `main.go` 里把适配器注册进 `channelhub.New(...)` 并注入 engine 与面板。
3. 如果该平台有新的发送形式，扩展 `channel.Capabilities` 与 Hub 校验，而不是在
   engine 里写平台分支。

**多适配器：** 渠道注册表按 `ChannelID` 分发，出站校验和事件入库都不假设只有一个
渠道。内置适配器通过 `EventSource` 推送事件；扩展适配器通过
`RELAYBOT_EXT_LISTEN` 注册，并用 `POST /events` 提交统一事件。

如果希望“不重编译就能加载新平台”，使用扩展适配器协议（回环 HTTP + SSE + JSON）
即可。内置适配器仍编译进宿主，适合需要强类型、与宿主同生命周期或直接管理子进程的
平台（例如微信的 Golem Core）。宿主本身只保留 `channel` 统一模型和渠道注册表；
没有 Golem Core 的机器也能正常启动，只是不会安装微信渠道。

## 构建

Windows：

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\build.ps1
```

macOS / Linux：

```sh
./scripts/build.sh          # 或 make -f scripts/Makefile build
make -f scripts/Makefile cross   # 交叉编译 windows/amd64、linux/amd64、darwin/arm64
```

构建使用 `CGO_ENABLED=0`，产出宿主和两个内置插件。Golem Core 是微信渠道的可选
依赖：构建脚本发现 Core 可执行文件时会复制到 `dist\core\golem-core.exe`，没有时
只给出警告，宿主编译产物仍然可用（此时不安装微信渠道，扩展适配器仍可注册）。

> Core v1.0.0 启动时要访问 `https://ovvo.eu.org/version` 拉取客户端版本，并与微信
> 服务器同步时间。完全离线、或到微信服务器不通的开发机会在启动阶段失败（日志为
> “拉取 mac/win 客户端版本失败”或“获取时间失败”），这类环境请在服务器上做联调。

发布包只包含以下白名单，`data\`、日志和临时目录不会被打包：

```json
"include": ["dist/relaybot.exe", "dist/core/**", "dist/plugins/**"]
```

## 本地运行

```powershell
cd .\dist
.\relaybot.exe
```

- 默认监听 `127.0.0.1:8090`，默认 Core 地址 `127.0.0.1:18080`；地址必须是回环地址，
  否则拒绝启动。
- 没有 Golem Core 可执行文件的机器（例如只跑其他渠道的 macOS/Linux）也能启动：
  面板、插件和数据库正常，`/readyz` 不把“未安装 Core”算作故障，只有 `/qr` 和
  微信渠道不可用。
- 首次运行会创建 `dist\data\setup-token.txt`，其中是一次性初始化令牌。
- 浏览器打开 <http://127.0.0.1:8090/setup>，填入令牌并设置管理员密码（至少 10 位）。
  初始化完成后令牌文件被删除，`/setup` 自动跳转 `/login`。
- Core 许可证不需要手工准备。Core 首次启动时如果配置里没有许可证，会按登录的
  微信账号自动向授权服务拉取并写回 `core\data\config.toml`；宿主后续启动会复用
  该值。前提是机器能访问外网，且微信账号本身有授权。若 Core 日志出现
  `拉取许可证失败` 或 `无许可权限，请检查许可证`，检查出网和账号授权状态。
- 登录后打开 `/qr`，在**服务所在机器**上扫码完成微信登录；二维码不会经由隧道或
  远程浏览器代扫。

健康检查：

| 路径 | 说明 |
| --- | --- |
| `/healthz` | 进程存活，固定返回 200，供反向代理或监控使用 |
| `/readyz` | 检查数据库、Core 可达性和插件状态，异常时返回 503 |

## 环境变量

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `RELAYBOT_LISTEN` | `127.0.0.1:8090` | 面板监听地址，必须是回环地址 |
| `RELAYBOT_CORE_ADDR` | `127.0.0.1:18080` | Core 监听地址，必须是回环地址 |
| `RELAYBOT_DATA_DIR` | `<根目录>\data` | 数据目录（数据库、令牌、插件数据、Core 配置） |
| `RELAYBOT_CORE_EXE` | `<根目录>\core\golem-core.exe` | Core 可执行文件 |
| `RELAYBOT_BUILTIN_PLUGINS_DIR` | `<根目录>\plugins` | 内置插件清单根目录 |
| `RELAYBOT_PUBLIC_URL` | 空 | 反向代理后的外部地址；设置后会话 Cookie 使用 `Secure` |
| `RELAYBOT_PLUGIN_CONCURRENCY` | `4` | 单插件并发上限（1–16） |
| `RELAYBOT_PLUGIN_TIMEOUT` | `15` | 插件调用超时秒数 |
| `RELAYBOT_PLUGIN_IDLE_TIMEOUT` | `300` | 插件进程空闲多少秒后自动停止；下次调用时按需拉起，`0` 表示关闭 |
| `RELAYBOT_EXT_LISTEN` | 空 | 扩展适配器协议监听地址；空表示不启用，非空时必须是回环地址 |
| `RELAYBOT_EXT_ALLOWLIST` | 空 | 允许非回环注册的扩展来源，逗号分隔；空表示只接受回环 |
| `RELAYBOT_LOG_DIR` | `<根目录>\logs` | 日志目录覆盖，由部署环境注入 |

根目录的判定：若当前目录是 `dist`，或当前目录没有 `go.mod` 且可执行文件
旁存在 `core\`，则以可执行文件所在目录为根。

## 使用

### 默认账号与权限

- 管理面板只有一个管理员账号，密码使用 bcrypt 保存。
- 设置页的 `owner_ids` 填写机器人主人 wxid，逗号、空格或分号分隔；owner 绕过 ACL，
  拥有全部权限。
- 设置页的 `admin_ids` 填写机器人管理员 wxid。管理员可管理系统级默认策略、任意群的
  插件策略/成员例外，以及群管理员和插件管理员；不能全局启停插件，也不能增删
  owner/admin。
- `bot_names` 可补充机器人被称呼的名字，用于**句首唤醒**；Core 登录账号的昵称也会
  自动加入，账号 wxid 不会作为口头称呼。
- 唤醒判定只认平台证据：群消息里的 @ 必须出现在 Core 的 `Remind` wxid 列表中，引用
  必须指向机器人自己的消息；**不会**因为消息正文里写了“@机器人”或昵称就当成唤醒，
  这类文本可以伪造。私聊消息视为直接对机器人说话。
- 句首唤醒：剥离平台确认的 @ 前缀后，消息以机器人名称或 `bot_names` 开头，才算
  唤醒；句中提到名字不算。英文名要求词边界，避免 `helperbot` 唤醒 `helper`。
- 关键词按首个词边界匹配，例如 `echo 你好`；`/help` 始终保留，未知斜杠命令只回复
  帮助。

### 控制台

管理面板使用左侧导航，分为“运行（总览/插件/消息）”“配置（权限/设置）”
“诊断（数据）”；窄屏时导航折叠为顶部横向栏。右下角的 `log` 按钮随时打开
终端式运行日志浮层。

- **插件页**：列出每个插件注册的斜杠命令（完整路径、别名和“管理员/所有人”作用域）
  以及能力、关键字、状态；工作台、启停、热重载、覆盖上传入口都在这里。上传安装的
  非系统插件可以卸载（删除插件文件、策略和配置，保留其私有数据目录）；内置插件只能
  停用或还原内置版本。插件进程空闲 300 秒后自动停止，下次调用时按需拉起。
- **运行日志浮层**：点击右下角 `log` 按钮打开终端式日志面板，默认读取
  `<日志目录>\relaybot.log` 最新的 200 条（按 512 KiB 窗口向前翻页，单行 8 KiB）。
  最底部是最新日志，向上滚动到顶部时自动加载更早的 200 条，关闭面板即停止加载；
  支持级别与文本筛选。运行日志包含插件 stderr，可能含有消息内容，仅管理员可见，
  宿主不做脱敏。
- **权限页**：按插件配置默认策略、群策略、群管理员、插件管理员和成员例外，详见下一节。
- **数据页**：只读 SQL 查看器，数据库连接以只读模式打开，不能写入。
- 侧栏底部（登录页在右上角）有明暗切换，选择保存在浏览器本地；未选择时跟随系统。

### 按群权限

策略由宿主在调用插件之前执行，插件不能在运行时自行放行。

- **系统级默认策略**：为所有群设定**默认启用/停用**和关键字唤醒方式；没有配置时等同
  “启用 · 需要唤醒”。这是“只对少数群开放”的入口：先把默认设为停用，再给目标群添加并
  启用策略；没有单独策略的群（包括以后新建的群）都保持停用。
- **群策略**：每个群用一个下拉框选择 `跟随系统默认（启用/停用）`、`需要唤醒`、
  `不需要唤醒` 或 `停用该插件`；保存过的群行整行覆盖默认值，选择“跟随系统默认”会
  删除该群策略行。
- **关键字唤醒**：`需要唤醒`（平台确认的 @、引用机器人消息，或句首称呼机器人名字）、
  `不需要唤醒`（关键字命中即响应）；群策略还可以选 `跟随系统默认`。唤醒方式只影响
  关键字；启用/停用同时决定关键词和命令是否可用。私聊不受群策略影响。
- **群管理员**：在本群可执行 owner 作用域的插件命令，不获得面板权限，不跨群，也
  不绕过 ACL。可由 owner/admin 用 `/relaybot grant group-admin` 或在权限页设置。
- **插件管理员**：只管理本群指定插件的策略、成员例外，并可执行该插件的 owner 作用域
  命令；不能跨群、跨插件，也不能再授予他人。在权限页的群卡片或 `/relaybot` 命令中设置。
- **成员例外**：复用 ACL 的 member 规则，按插件 + 群生效。禁止名单优先；“仅允许
  名单”一旦存在，本群其他成员对该插件默认不可用。
- **检查顺序**：全局启用 → 群策略 → 命令权限（owner/admin/群管理员/插件管理员）→
  ACL。群内停用的插件会把消息标记为 `plugin_disabled_in_group`，便于在消息页排查
  为什么没有响应。
- **切换插件即时生效**：权限页切换插件下拉后自动加载该插件自己的策略；每个群卡片会
  标明“本插件已配置”或“跟随系统默认”，不同插件互不影响。
- **添加群策略**：群策略卡顶部的“添加群策略”可以从已知群（会话记录 + 名称缓存）中
  选择，也可以直接填写 `…@chatroom`。添加即对该群启用；群 ID 的 `@chatroom` 后缀会
  统一为小写，Core 只接受这个格式。

### /relaybot 宿主命令

宿主保留命令根 `/relaybot`（别名 `/权限`），在插件路由之前拦截，因此**不需要 @ 机器人**，
也不受插件群策略和 ACL 限制——群被停用后管理员仍能自救。插件命令根不能注册为
`relaybot`/`权限`，插件启动时会直接报命令冲突。

角色与作用域：

| 角色 | 授予方式 | 作用域 |
|---|---|---|
| owner | 设置页 `owner_ids` | 全局 |
| admin | 设置页 `admin_ids`，或 owner 的 `/relaybot grant admin` | 全局（除全局启停、owner/admin 名单） |
| 群管理员 | `/relaybot grant group-admin`、权限页 | 仅该群 |
| 插件管理员 | `/relaybot grant plugin-admin`、权限页 | 仅该群 + 该插件 |

任何人都不能授予超过自己的权限：只有 owner 能增删 admin，群管理员不能设置群管理员，
插件管理员不能再授予他人。

查询：

```
/relaybot                          # 等同 help，按角色过滤
/relaybot whoami                   # 我在这里是什么角色
/relaybot plugins [群]             # 各插件在该群的开关与唤醒策略
/relaybot perm get <插件> [群]
/relaybot acl list <插件> [群]
```

修改：

```
/relaybot perm set <插件> <on|off|inherit|require|never> [群]
/relaybot perm default <插件> <on|off|inherit|require|never>   # 系统级默认，需 admin+
/relaybot acl add <插件> <allow|deny> [@成员...] [群]
/relaybot acl remove <插件> [@成员...] [群]
```

`inherit` 表示“跟随上一级”：`perm set … inherit` 删除该群策略行，`perm default …
inherit` 删除默认行并恢复内置默认（启用 · 跟随会话）。

需要指定成员的宿主命令以消息里真实的 @ 列表为准：命令会作用于该条消息 @ 到的所有
成员（机器人自己会被排除）。没有真实 @ 时仍可像以前一样写 wxid 或昵称。

角色与全局启停：

```
/relaybot grant admin [@成员...]                               # 仅 owner
/relaybot revoke admin [@成员...]                              # 仅 owner
/relaybot grant group-admin [@成员...] [群]                    # owner/admin
/relaybot revoke group-admin [@成员...] [群]
/relaybot grant plugin-admin [@成员...] <插件> [群]            # owner/admin/群管理员
/relaybot revoke plugin-admin [@成员...] <插件> [群]
/relaybot plugin enable <插件>                                 # 仅 owner
/relaybot plugin disable <插件>                                # 仅 owner
```

约定：

- `<成员>` 支持 wxid、`@某人` 或本群昵称；昵称不唯一时会提示改用 wxid。
- 群聊内省略 `[群]` 默认当前群；**私聊中所有群作用域命令必须带群名或群 ID**。
- 群名支持完整名称和唯一前缀；同名群会列出编号与 ID，请改用 ID 重试。也接受未在
  本地缓存过的显式 `…@chatroom` ID。
- 每条命令每人 2 秒冷却；成功回复一行结果，失败回复原因与用法。
- 写操作写入审计：`perm.grant` / `perm.revoke` / `perm.policy` / `perm.acl`，detail
  记录 `group=`、`plugin=`、`role=`、`source=group|private`。

`/help` 会在插件命令之后追加当前角色可用的宿主命令；普通成员看不到这一节。

### 名称补全

消息 payload 不一定带昵称，权限页和消息页在缺失时会显示 wxid / 群 ID。点击群卡片上的
**同步名称** 会把该群加入后台队列，由宿主串行调用 Core：

- `POST /api/contact/detail`：批量取联系人/群名称（备注优先，其次昵称）；
- `GET /api/chatroom/members/{chatroom}`：取群成员昵称和群名片。

这两类接口调用过频会导致账号异常，所以：

- 所有调用经过单一后台队列，两次调用至少间隔 30 秒，一次最多 50 个 ID，每轮最多同步
  一个群的成员；
- 结果写入 `conversations.title`、`contacts`、`room_members`，成功一次后 7 天内不再
  重复获取；失败按 10 分钟 / 1 小时 / 6 小时 / 24 小时退避；
- 新消息里缺少名字时只会入队，绝不在消息处理路径上直接请求 Core；
- 手动同步同一群有 2 分钟冷却。

消息页的“发送者”和“会话”列会优先显示已缓存的名称，名称缺失时仍显示原始 ID。

### 路由顺序

1. **宿主命令**：`/relaybot`（别名 `/权限`）先交给宿主权限处理器，跳过插件群策略和
   ACL，命中后直接回复并写审计。
2. **插件斜杠命令**：`/echo hi` 交给插件命令系统，群聊回复目标仍是群，实际发言人在
   `Member` 中。
3. **关键字**：命中插件清单或面板里配置的关键字后，调用
   `relaybot.keyword.invoke.v1`。
4. **唤醒但无 AI 插件**：平台确认的 @、引用机器人、句首称呼机器人名字的群消息，
   或私聊消息，会被记录为 `assistant_not_installed`。AI 将来以插件形式接入后，
   这一步才会产生回复。
5. 其余消息标记为忽略并记录原因，便于在“消息”页排查。

所有入站消息先去重后入库（`core_key`/`core_id`/`core_new_id`），回复文本同样入库；
发送结果未知时不会自动重试，避免重复回复。

## 插件

内置插件位于 `plugins\<id>\`，`plugin.json` 字段：

```json
{
  "id": "echo",
  "name": "回显插件",
  "version": "1.0.0",
  "description": "示例关键字与命令插件",
  "author": "relaybot",
  "executable": "echo.exe",
  "capabilities": ["relaybot.keyword.invoke.v1"],
  "keywords": [{"keyword": "echo", "aliases": ["回显"]}]
}
```

- 目前实际使用的能力：`relaybot.keyword.invoke.v1`（关键字与斜杠命令）和
  `relaybot.plugin.admin.v1`（面板控制台）。
- `relaybot.ai.decide.v1` 作为未来 AI 插件的协议名保留，宿主当前不调用它；声明该
  能力的本地插件不会让宿主产生 AI 回复，宿主也不会注册该能力。
- 插件可以在 `plugin.json` 里声明自绘工作台：

  ```json
  "console": {"mode": "html", "title": "史官工作台"}
  ```

  声明后，面板会把插件 `ui` 管理动作返回的 HTML 片段放进
  `sandbox="allow-scripts"` 的 iframe（不启用 `allow-same-origin`），操作通过
  postMessage 桥转发到带 CSRF 校验的 JSON 接口。必须同时声明
  `relaybot.plugin.admin.v1`。声明自绘工作台的插件只使用 iframe 工作台，不再提供
  通用卡片视图。沙箱文档自己发起的导航（`location.reload()`、改 `location.search`
  或同工作台链接）属于跨站请求，不会带上 `SameSite=Strict` 的会话 Cookie，因此页头
  “刷新”、筛选和分页都由父页面带 Cookie 重新导航 iframe；插件脚本应改用
  `relaybotConsole.reload()` / `relaybotConsole.navigate(url)`，同工作台的普通 `<a href>`
  会被宿主注入的桥自动接管。
- 沙箱 iframe 没有同源身份，浏览器不会发送 `SameSite=Strict` 的会话 Cookie，
  因此宿主会把插件 HTML 里的控制台资产 URL 改写为带 10 分钟签名的链接。签名绑定
  插件 ID、相对路径和过期时间，未签名或篡改过的资产请求返回 401。
- `tool_groups` 可选，用来告诉未来的 AI 插件哪些命令属于同一类能力、什么时候加载；
  宿主只做校验和裁剪，当前不消费。`commands` 是命令路径（不含斜杠），例如
  `[["sg","add"]]`。
- 宿主导入内置插件时计算可执行文件 SHA-256，运行时校验，不匹配则拒绝启动。
- 插件数据目录：`<数据目录>\plugins\<id>\data`。
- 插件锁：`<数据目录>\plugins\<id>\run\plugin-<id>.lock`，用于防止同一插件被多个
  宿主实例同时运行。**不要删除锁文件。**
- 面板最多启用 10 个插件，硬上限 20 个；命令、关键字和 ACL 规则按插件单独保存。
- 插件通过 SDK 的 Host 接口发送文本、图片、查询联系人/群、申请会话。
- 插件面向统一能力，不直接接触平台：`adapters/golemplugin/hostcap` 把旧插件
  请求经 `channelops.Backend` 交给渠道适配器（当前是微信 Core）。平台核心只依赖
  `internal/pluginabi` 的中立模型，不 import Golem SDK。

## 史官插件（archive）

按群聊隔离的图片档案。每条记录由一张引用图片和若干标签组成，查询时把当前会话里
所有匹配的图片按入库顺序拼成一张长图发回。

- 关键词 `史官`：
  - `史官 <标签...>`：查询当前群聊（私聊则为当前用户）的档案并发送长图。多个标签
    需要同时匹配。
  - `史官 记录 <标签...>`：必须引用一张图片；创建待审批记录，并返回记录编号。
- 管理员斜杠命令（`scope:"owner"`，普通用户无法执行）：
  - `/sg add <标签...>`：引用图片后直接入库，不经过审批。
  - `/sg list [-a]`：查看待审批记录；`-a` 查看所有会话。
  - `/sg y [编号|标签|-a]`：同意最新一条、指定编号/标签，或当前会话全部。
  - `/sg n [编号|标签|-a]`：拒绝，参数同上。
- 面板“插件 → 控制台”：默认打开史官自绘工作台——一行摘要、会话/标签筛选、缩略图
  网格、右侧详情抽屉和底部批量操作条，可按状态分段并分页；缩略图与原图由宿主资产
  路由直接读取。待审批记录可单条或勾选批量批准/拒绝/删除，已入库记录可删除，每条
  记录都能编辑标签（保存后立即影响 `史官 <标签>` 查询）。
- 群名和发送人昵称优先来自入站消息的 `room_name`/`receiver_name`，并写入宿主
  `contacts`/`room_members`；无法解析时显示原始 ID。
- 数据保存在 `plugins\archive\data` 下：`archive.log` 是 append-only JSONL，
  `blobs\` 保存规范化后的 PNG，`thumbs\` 保存控制台用的 JPEG 缩略图。记录只属于
  创建它的群聊，不会跨群查询。

## 插件调试

开发桥已删除。插件调试直接在本机真实宿主里完成：用独立数据目录和回环端口启动
`relaybot`，在控制台「插件」页安装或覆盖插件，观察宿主日志和插件工作台。插件回复
仍走宿主当前安装的适配器（没有适配器时只做路由与落库，不会外发）。

```powershell
$env:RELAYBOT_DATA_DIR = "$PWD\.dev-data"
$env:RELAYBOT_LISTEN = "127.0.0.1:18090"
$env:RELAYBOT_CORE_ADDR = "127.0.0.1:18091"
go build -o .\dist-dev\relaybot-dev.exe .\cmd\relaybot
.\dist-dev\relaybot-dev.exe
```

联调结束后删除 `.dev-data` 和 `dist-dev`；不要复用正式数据目录。

## 安全

- 面板和 Core 都只允许回环监听，公网入口只能由反向代理转发到回环地址。
- 会话 Cookie：`HttpOnly`、`SameSite=Strict`，配置 `RELAYBOT_PUBLIC_URL` 后加 `Secure`。
- 每个会话独立 CSRF Token；所有写操作校验 CSRF 和同源 Origin。
- 表单页使用 `Referrer-Policy: same-origin`。Chromium 在 `no-referrer` 下会把表单
  POST 的 `Origin` 序列化为 `null`，导致同源校验误判；不要改回 `no-referrer`。
- 登录限速：同一来源 15 分钟内最多 6 次失败。
- 初始化令牌一次性使用，比较使用常量时间；管理员密码最短 10 位。
- 敏感文件（Core Token、数据库、初始化令牌）通过 Windows ACL 收紧，仅当前用户/
  管理员可读；不记录许可证、Core Token 或完整消息正文到日志。
- 发布包不包含 `data\`、日志、数据库、令牌或临时目录；不要手工把 `dist\data`
  加进白名单。

## 部署

宿主对运行环境只有两点要求：绑定回环地址，并提供 `/healthz`（存活）和 `/readyz`
（就绪）。HTTPS、反向代理、进程守护、日志收集和升级回滚由外部部署方案负责；
本仓库不包含部署描述和平台脚本。本机的构建/发布脚本放在 `scripts\`，已
gitignore，不随仓库分发。

## 测试

```powershell
go build ./...
go vet ./...
go test ./...
```

测试不依赖真实的 Core 或微信账号：适配器、引擎、Hub 都用 fake 实现；存储测试使用
临时 SQLite 文件。

## 已知限制与路线图

- **微信适配器仍编译进宿主**：扩展适配器协议已经可用，但微信仍作为内置适配器运行，
  因为它需要直接管理 Golem Core 子进程。后续可以把 Core 管理也移到外部适配器。
- **macOS/Linux 仍是实验支持**：Unix 进程身份识别、进程组清理、非 Windows 可执行
  文件校验都已实现，三端交叉编译通过；但还没有在真实 macOS/Linux 机器上跑过完整
  回归和 Core/插件联调。
- **能力矩阵尚未下发给插件**：矩阵目前用于 Hub 的出站和群管理校验；engine 不会
  因为 `Reply` 不支持就把引用回复降级成普通文本，插件也读不到矩阵。真正的
  “按能力降级”需要在 engine 或插件请求上下文里补上矩阵。
- **微信文件/视频入站尚未下载**：Core 没有稳定的文件/视频下载接口；图片和语音已经
  落为宿主 blob，文件/视频目前只保留可读占位文本。
- **群管理尚未接到宿主命令**：模型、Hub 校验和微信适配器已经实现，但还没有
  `/relaybot` 管理命令、宿主角色校验、审计和插件授权层。
- **旧插件 ABI 仍是 Golem SDK**：`adapters/golemplugin` 负责把它翻译成
  `internal/pluginabi`；平台核心已无 SDK 依赖，但插件进程本身仍按旧 ABI 运行。
  迁移目标是扩展协议的 `invoke`/`calls`，完成后再删除 `third_party/golem-sdk`。
- 微信侧转发、撤回他人消息未实现；撤回只支持自己发出的消息。
- 同一数据目录只应运行一个宿主实例（插件锁只保护插件进程）。
- 未实现消息定时清理；长期运行需自行关注 `relaybot.db` 体积。
- AI、记忆和人格已从宿主移除，将来以插件形式回归；`relaybot.ai.decide.v1` 等协议名
  已为它们保留。
