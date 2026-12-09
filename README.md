# RelayBot 宿主

本仓库是 RelayBot 的**宿主**（host）：管理渠道适配器、消费平台事件、持久化消息与
媒体、维护账户状态，并提供同源管理面板与插件运行时。宿主与具体平台无关；**单独
运行时不包含任何渠道**，需要外部适配器进程通过扩展协议接入后才有消息收发能力。

平台适配器与业务插件在兄弟仓库中实现，**随后开源**；本仓库不包含任何平台适配器、
业务插件或模型调用。

## 项目状态

- 早期开发阶段，接口与包结构仍可能调整。
- 宿主核心已实现；Windows 上有完整支持（含托盘桌面壳），macOS / Linux 为**实验
  支持**：交叉编译与单元测试通过，但尚未做完整真机回归。
- 适配器、插件仓库尚未公开；本 README 不链接尚未上线的仓库地址。

## 这是什么 / 不包含什么

**是**：统一渠道模型、消息引擎、SQLite 存储、blob 媒体目录、扩展协议服务端、
插件运行时与本机 runner、管理面板、Windows 托盘壳、发行打包。

**不包含**：内置渠道或平台适配器；业务插件；大模型调用；平台私有运行时（例如
平台客户端、登录态、私有 CDN 解析）——这些由适配器自行管理。

## 功能

- **统一渠道模型**：渠道、会话、发送者、消息、出站请求与回执与平台无关；适配器
  用能力矩阵声明每个平台支持什么，宿主据此校验，而不是在引擎里写平台分支。
- **扩展协议**：适配器和插件都是独立进程，向宿主注册并收发统一事件；接入新平台
  不需要重新编译宿主。
- **消息引擎**：事件去重、同会话乱序重排、暂存媒体提升、消息入库、会话与联系人
  缓存，以及按渠道路由的触发与分发。
- **媒体**：适配器把字节上传到宿主 blob 暂存区，消息落库前提升为永久媒体；插件
  读取媒体时使用短期签名下载地址。
- **管理面板**：总览、消息检索与导出、适配器与登录入口、插件安装与授权、访问
  控制、审计、只读数据库查询、运行日志。
- **插件运行时**：触发器与消息事件订阅、工具调用、宿主能力授权（消息、媒体、
  历史、渠道清单等）、进程插件与 JS 脚本插件。
- **本机 runner**：按包安装、启动、停止和重启插件与适配器进程，管理其日志与
  私有数据目录。
- **Windows 桌面壳**：托盘管理 host 与 runner 子进程、首次初始化、端口与数据
  目录设置、日志查看、退出时回收整棵进程树。

## 前置条件

| 场景 | 要求 |
| --- | --- |
| 运行发行包 | Windows x64，或 Linux x64（macOS 需源码构建，实验支持） |
| 源码构建 | Go **1.27.3** 或更高（见 `go.mod`） |
| 构建发行包 | PowerShell 7；Windows 上还需 GNU tar（Git for Windows 自带） |
| 运行时依赖 | 无。宿主不需要平台账号或平台运行时即可启动 |

## 快速开始

### 方式一：发行包运行

发行包由维护者构建，命名如下（也可按下一节从源码构建）：

- Windows：`RelayBot-<version>-windows-amd64.zip`
- Linux：`RelayBot-<version>-linux-amd64.tar.gz`

**Windows**：解压后双击 `RelayBot.exe`。托盘壳会启动 host 与 runner，并在首次
运行时打开初始化页面。

**Linux**：解压后执行 `./install.sh`，安装到 `/opt/relaybot` 并启用两个 systemd
unit（宿主与 runner）；也可以直接前台运行：

```bash
./relaybot --mode=host
```

首次初始化：

1. 打开日志中给出的 `/setup` 地址（默认 `http://127.0.0.1:8090/setup`）。
2. 填入 `<data>/setup-token.txt` 里的令牌，设置管理员密码（至少 10 位）。
3. 完成后令牌文件会被删除；之后从 `/login` 登录管理面板。

验证：

```bash
curl -fsS http://127.0.0.1:8090/healthz   # 进程存活，固定 200
curl -fsS http://127.0.0.1:8090/readyz    # 数据库就绪；异常时 503
```

### 方式二：源码构建运行

```bash
git clone https://github.com/wisdomLei/relaybot.git
cd relaybot
```

构建入口都在 `scripts/`：

| 入口 | 用途 |
| --- | --- |
| `make -f scripts/Makefile build` | 开发构建（规范入口，输出到 `dist/`） |
| `sh scripts/build.sh` | macOS / Linux 便捷包装 |
| `.\scripts\build.ps1` | Windows 便捷包装 |
| `pwsh -NoProfile -File ./scripts/build-release.ps1 -Version <version>` | 发行包（见下文「部署」） |

Windows：

```powershell
.\scripts\build.ps1
.\dist\relaybot.exe
```

Linux / macOS：

```bash
sh scripts/build.sh
./dist/relaybot       # 非 Windows 默认前台运行 host
# 或显式指定：
./dist/relaybot --mode=host
```

三个开发入口都只构建 `./cmd/relaybot`，使用相同的 go build 参数
（`CGO_ENABLED=0`、`-trimpath -buildvcs=false -ldflags "-s -w"`），产物写入 `dist/`。

同一个二进制有三种模式：

| 启动方式 | 行为 |
| --- | --- |
| 不带参数 | Windows 进入托盘壳（并启动 host + runner）；其他平台前台运行 host |
| `--mode=host` | 只运行宿主核心 |
| `--mode=runner` | 运行本机 runner，托管插件与适配器包 |

首次运行会创建数据目录（默认 `<安装根>/data`）、`setup-token.txt` 和
`runtime.json`。安装根的判定：当前目录有 `go.mod` 时使用当前目录（源码运行），
否则使用可执行文件所在目录。之后按上面的初始化步骤打开 `/setup`。

> 只运行 host 时没有 runner，无法从面板安装/启动插件与适配器包。需要包托管时，
> 另起 `--mode=runner` 并配置 `RELAYBOT_RUNNER_TOKEN` 与宿主侧的
> `RELAYBOT_PLUGIN_RUNNER_URL` / `RELAYBOT_PLUGIN_RUNNER_TOKEN`。

健康检查端点：

| 路径 | 说明 |
| --- | --- |
| `/healthz` | 进程存活，固定返回 200，供反向代理或监控使用 |
| `/readyz` | 检查数据库，异常时返回 503；同时返回渠道快照 |
| `/api/status` | 需要登录；宿主状态、适配器进程与渠道、在线插件及计数 |

## 配置

优先级：**环境变量 > `relaybot.json` > 内置默认值**。`relaybot.json` 支持
`data_dir`、`listen`、`log_dir`、`sequence_window_ms`；相对路径按配置文件所在
目录解析。配置文件默认位于安装根，可用 `RELAYBOT_CONFIG` 或 `--config` 指定。

### 宿主

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `RELAYBOT_CONFIG` | `<安装根>/relaybot.json` | 配置文件位置；`--config` 优先 |
| `RELAYBOT_LISTEN` | `127.0.0.1:8090` | 面板与扩展协议共用监听地址；`auto` 表示扫描 8090–8199；默认必须是回环地址 |
| `RELAYBOT_BIND_LAN` | 空 | 设为 `1` 后允许绑定内网或组网地址（如 Tailscale）；此时面板登录页与扩展令牌对网络可达 |
| `RELAYBOT_DATA_DIR` | `<安装根>/data` | 数据目录（数据库、令牌、媒体、包） |
| `RELAYBOT_PUBLIC_URL` | 空 | 反向代理后的外部地址；设置后会话 Cookie 使用 `Secure` |
| `RELAYBOT_EXT_LISTEN` | 空 | 可选；额外开一个只服务扩展协议的监听地址，一般不需要 |
| `RELAYBOT_EXT_ALLOWLIST` | 空 | 允许非回环注册的扩展来源，逗号分隔；空表示只接受回环 |
| `RELAYBOT_LOG_DIR` | `<安装根>/logs` | 日志目录覆盖 |
| `RELAYBOT_SHUTDOWN_TOKEN` | 空 | 桌面壳调用 `POST /internal/shutdown` 的令牌；空表示关闭该端点 |
| `RELAYBOT_PLUGIN_RUNNER_URL` | 空 | 本机 runner 的回环地址；空表示不托管包 |
| `RELAYBOT_PLUGIN_RUNNER_TOKEN` | 空 | 与 runner 的 `RELAYBOT_RUNNER_TOKEN` 相同 |
| `RELAYBOT_SEQUENCE_WINDOW_MS` | `200` | 同一会话乱序事件的重排窗口（毫秒），取值 0–500；非法值回退 200 |

### 本机 runner

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `RELAYBOT_RUNNER_LISTEN` | `127.0.0.1:8791` | runner 回环监听地址 |
| `RELAYBOT_RUNNER_TOKEN` | 必填 | 与宿主 `RELAYBOT_PLUGIN_RUNNER_TOKEN` 相同 |
| `RELAYBOT_PACKAGE_ROOT` | `data/packages` | 包根；插件与适配器都在其下 |
| `RELAYBOT_RUNNER_DATA_DIR` | `data/plugins` | 插件私有数据根 |
| `RELAYBOT_RUNNER_LOG_DIR` | `logs/plugins` | runner 日志目录 |

### 适配器（外部进程）

适配器有自己的配置项（例如它本机的登录/扫码管理页地址），由各适配器仓库的文档
说明；宿主侧只通过 `RELAYBOT_EXT_*` 控制扩展协议接入。宿主不读取、也不代理
适配器的私有配置。

## 架构与概念

```text
浏览器 / 反向代理（HTTPS）
        │  转发到回环地址
        ▼
127.0.0.1:8090  宿主（host）
        ├── 管理面板、/healthz、/readyz、/api/status
        ├── 扩展协议入口 /v1（与面板同端口）
        ├── 消息引擎：去重 → 乱序重排 → 媒体提升 → 入库 → 触发/分发
        ├── ChannelHub：按渠道校验并分发出站
        │     └── 适配器独立进程（由 runner 或管理员启动）
        ├── SQLite  data/relaybot.db
        ├── 媒体目录  data/media（blob 暂存与永久媒体）
        └── 本机 runner  127.0.0.1:8791（托管插件与适配器包）
              ├── data/packages/plugins/<id>/<version>/
              └── data/packages/adapters/<id>/<version>/
```

消息路径：

1. 适配器把平台消息翻译成统一事件，经 `POST /v1/sessions/{id}/events` 交给引擎。
2. 引擎去重、提升暂存媒体、持久化消息，并更新会话与联系人缓存。
3. 引擎按渠道路由规则判断是否触发插件，并把消息事件投递给订阅了该事件的插件。
4. 插件请求发送消息时，`ChannelHub` 按能力矩阵校验后交给对应适配器；适配器回传
   回执。

核心概念：

- **ChannelID / 渠道**：一个适配器实例，例如 `platform:account`。同一个人在不同
  渠道是两个不同的发送者。
- **Conversation / Actor / Message**：会话、发送者与统一消息模型；平台原始结构
  只出现在适配器私有的透传字段里。
- **能力矩阵**：每项能力声明为 `supported`、`conditional`（带机器可读约束）或
  `unsupported`（带原因）。宿主在调用适配器前统一校验，拒绝不支持的操作。
- **宿主能力**：插件在清单中申请、管理员在面板逐项授权的宿主功能，如历史消息、
  媒体读取、发送消息、工具调用、渠道清单。
- **消息事件订阅**：插件可以订阅 `message.created` 等事件，而不只是被关键词
  触发。

更多设计说明见 [`docs/host-architecture.md`](docs/host-architecture.md)、
[`docs/unified-model.md`](docs/unified-model.md) 与
[`docs/platform-boundaries.md`](docs/platform-boundaries.md)。

本机运维可以用 `relaybot ctl plugin ...` 查看和操作插件进程（启动、停止、重启、
日志），见 [`docs/plugin-control-cli.md`](docs/plugin-control-cli.md)。

## 适配器与插件开发

适配器和插件都以**独立进程**接入宿主，通过扩展协议注册，不需要把代码编译进宿主：

- 适配器依赖公开 SDK 的 `sdk/channel`、`sdk/channel/protocol`、`sdk/channel/extension`
  （`github.com/wisdomLei/relaybot/sdk`），不得 import 宿主的 `internal/...`；出站命令
  经 SSE 接收，回执经 HTTP 返回。
- 插件按 `plugin.json` 打包，由 runner 安装和托管；可声明触发器、消息事件订阅、
  工具与宿主能力申请。插件契约见 [`docs/plugin-contract.md`](docs/plugin-contract.md)。
- 扩展协议（注册清单、帧、错误映射、blob 上传/下载、登录帧）见
  [`docs/extension-protocol.md`](docs/extension-protocol.md)。

适配器、插件仓库**随后开源**；在此之前，本仓库只提供宿主与协议实现。宿主启动后
没有任何内置渠道，面板、扩展协议与数据库仍可正常工作。

## 测试

```bash
go build ./...
go vet ./...
go test ./...
```

等价的 Makefile 入口（在仓库根目录执行）：

```bash
make -f scripts/Makefile test   # go test ./...
make -f scripts/Makefile vet    # go vet ./...
```

测试不依赖真实平台账号或平台运行时：宿主测试使用假适配器与临时 SQLite 文件。
CI（`.github/workflows/ci.yml`）在 Linux、Windows、macOS 上用 `GOWORK=off`
依次运行构建、vet 与测试。

交叉编译检查（CGO 关闭）：

```bash
GOOS=linux   GOARCH=amd64 CGO_ENABLED=0 go build ./...
GOOS=darwin  GOARCH=arm64 CGO_ENABLED=0 go build ./...
```

`make -f scripts/Makefile cross` 会按 windows-amd64、linux-amd64、darwin-arm64
三个平台把宿主交叉编译到 `dist/cross/`。如果在包含多个仓库的 `go.work` 父目录下
工作，可加 `GOWORK=off` 只验证本仓库。

## 目录结构

```text
relaybot/
  cmd/relaybot/                用户入口：桌面壳 / --mode=host / --mode=runner
  sdk/                         公开 SDK（嵌套 module：github.com/wisdomLei/relaybot/sdk）
    go.mod                     SDK module 定义，不依赖宿主任何包
    channel/                   平台无关的统一模型、能力矩阵、blob 与扩展协议类型
    channel/protocol/          扩展协议清单、帧与错误映射
    channel/extension/         适配器侧的扩展协议客户端
  internal/
    adapterpkg/                适配器包校验与解包（不执行）
    adapterruntime/            已安装适配器的宿主侧生命周期
    app/                       host/runner 组装根、runtime.json、优雅关闭
    blobsign/                  插件媒体下载的短期签名
    blobstore/                 媒体目录：暂存/永久 blob 与过期清理
    channelhub/                渠道注册表：出站校验与分发
    channelstatus/             适配器账户状态注册表
    config/                    配置加载、监听地址与路径规则
    demo/                      demo 专用进程模式与种子数据
    desktop/                   Windows 托盘壳、首次初始化、进程监督
    dispatch/                  唤醒与触发规则（纯逻辑）
    domain/                    持久化类型
    engine/                    事件消费、媒体提升、入库、身份隔离
    extserver/                 扩展协议服务端（HTTP + SSE + blob 中转）
    hostlimits/                宿主统一的数值与结构限额
    jsonschema/                工具参数与设置 schema 的 JSON Schema 子集校验
    logging/                   日志基础设施
    pluginpkg/                 插件包校验与解包（不执行）
    pluginrunner/              宿主侧 runner 客户端与 runner 侧进程监督
    pluginruntime/             插件会话、宿主能力、安装/卸载、权限与范围
    process/                   子进程与进程树工具
    quoteref/                  引用消息的媒体回溯解析
    scriptplugin/              JS 脚本插件运行时（goja）
    security/                  令牌、密码与会话安全
    store/                     SQLite 读写（消息、会话、联系人、审计、错误）
    web/                       管理面板（页面、API、模板、前端资源）
  docs/                        架构、统一模型、扩展协议、插件契约等文档
  scripts/Makefile             开发构建规范入口（build/test/vet/cross/clean）
  scripts/build.sh             macOS / Linux 构建便捷包装
  scripts/build.ps1            Windows 构建便捷包装
  scripts/build-release.ps1    发行构建脚本（Windows zip + Linux tarball）
  scripts/linux/               Linux 安装脚本与 systemd unit
  .github/workflows/ci.yml     构建、vet、测试 CI（Linux/Windows/macOS）
  dist-release/                发行产物（本地生成，不入库）
  data/  logs/                 运行时数据与日志（本地生成，不入库）
```

## 部署

宿主只要求两件事：提供 `/healthz`（存活）与 `/readyz`（就绪），监听地址默认是
回环。HTTPS、反向代理、日志收集与升级回滚由外部部署方案负责。除非确实需要，
不要设置 `RELAYBOT_BIND_LAN=1` 把面板直接暴露到网络。

- **Linux**：发行包带 `install.sh` 和两个 systemd unit（宿主 / runner），安装到
  `/opt/relaybot`，环境变量在 `/etc/relaybot/*.env`。安装脚本会创建系统用户并
  启用服务；修改端口或数据目录后重启两个 unit。
- **Windows**：使用托盘壳管理 host 与 runner；退出托盘会回收整棵子进程树。
- 发行包包含 `LICENSE`、`THIRD_PARTY_NOTICES.md` 和 `licenses/`（按
  `模块路径@版本` 保存每个依赖的许可文本），不含 `data/`、日志、数据库或令牌。
- 同一数据目录只应运行一个宿主实例，否则会争用数据库与端口。

构建发行包：

```powershell
pwsh -NoProfile -File ./scripts/build-release.ps1 -Version <version>
```

产物写入 `dist-release/`：Windows zip、Linux tarball 与 `SHA256SUMS.txt`。

## 已知限制

- **没有内置渠道**：未接入适配器时，宿主可以启动、登录面板并正常读写数据库，
  但不会收发任何消息。
- **兄弟仓库尚未公开**：适配器与业务插件随后开源；在此之前无法接入真实平台。
- **macOS / Linux 为实验支持**（见「项目状态」）：交叉编译与测试通过，但未做
  完整真机回归；Windows 桌面壳仅 Windows 可用。
- **包托管需要 runner**：只运行 host 时不能从面板安装或启动插件/适配器包。
- **同一数据目录只运行一个宿主实例**。
- **未实现消息定时清理**：长期运行需自行关注 `relaybot.db` 体积。
- **群管理命令尚未暴露给插件**：能力模型与出站校验已就绪，但还没有对应的宿主
  命令入口。
- **媒体入站取决于适配器**：能否下载图片、语音、文件或视频由平台与适配器能力
  决定；宿主只负责 blob 存储与签名读取。
- **统一登录入口需要适配器实现**：宿主可以渲染扫码/账号密码表单并转发登录帧；
  适配器未实现时，仍可使用适配器自己的管理页登录。
- **历史消息的显示名无法回溯补全**：名称由适配器在事件中提供，宿主只按收到的
  名称更新缓存。

## 贡献

欢迎提交 Issue 与 Pull Request。提交前请确保：

```bash
go build ./... && go vet ./... && go test ./...
```

- 保持测试可离线运行，不依赖真实平台账号或外部服务。
- 协议或模型变更请同步更新 `docs/` 下对应文档，并说明兼容性影响。
- 平台适配器与业务插件的改动属于兄弟仓库，不在本仓库提交。

## 许可

本项目使用 [MIT License](LICENSE)。第三方依赖的许可与版权信息见
[`THIRD_PARTY_NOTICES.md`](THIRD_PARTY_NOTICES.md)；发行包内的 `licenses/`
目录按模块保存完整许可文本。
