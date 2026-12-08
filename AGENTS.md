# Project Coordination

This project may still be edited by multiple Claude Code and Codex CLI sessions.
To avoid stepping on each other:

- Look at the working tree before editing and keep changes scoped to the task.
- Do not revert or overwrite another session's unrelated uncommitted work.
- When finishing, report changed files, tests run, and remaining risks.
- 启动联调宿主时使用独立端口（`RELAYBOT_LISTEN` / `RELAYBOT_CORE_ADDR`）和独立数据目录；多个会话并行调试时复制出独立名称的可执行文件（如 `relaybot-dev.exe`），不要按 `relaybot.exe` / `golem-core.exe` 进程名批量结束进程。

# 工作区与仓库边界

- 本地工作区把三个独立 git 仓库放在同一个父目录：`relaybot`（本仓库，宿主）、
  适配器仓库、插件仓库；同目录下还有一个不入库的开发目录（可执行文件、数据、
  日志）。父目录里的 `go.work` 把三个模块连成一个 Go workspace。
- 依赖方向：适配器/插件只依赖宿主公开包（`channel`、`channel/protocol`、`channel/extension`），不要 import 宿主的 `internal/...`。宿主也不要反过来依赖适配器/插件仓库。
- 新增适配器或插件时放在对应仓库，不要把业务代码重新塞回宿主。

# 外部文档

- Golem Core / SDK 的 HTTP 接口文档以官方为准：<https://golem.apifox.cn/llms.txt>（文档站 <https://golem.apifox.cn>）。接口快照不随本仓库分发；涉及 Core 接口（语音转文字、下载语音、消息同步等）时现查官方文档，不要凭记忆猜接口。
- 构建入口随仓库分发：开发构建 `scripts/Makefile`（规范入口）、`scripts/build.sh`、`scripts/build.ps1`，发布构建 `scripts/build-release.ps1` 和 `scripts/linux/`（安装脚本、systemd unit）。其余本机调试脚本和部署描述留在本机 `scripts/`（已 gitignore，不入库）。部署平台、域名、反向代理和服务名属于外部部署方案，不写进仓库文档或代码。
- 用户可见发行物只有一个可执行文件：Windows `RelayBot.exe`，Linux `relaybot`。不要重新拆成多个用户可见 exe；host/runner/桌面壳通过 `--mode` 区分。

# 开发与发布流程

- 旧插件栈（Golem SDK ABI、`pluginhost`、`pluginabi`、`router`、`perm`、`hostcmd`、内置插件、控制台插件/权限页）已整体删除。不要在仓库里恢复这些目录或表格；业务插件将按 `docs/plugin-contract.md` 的扩展协议重新实现。
- 扩展适配器调试：在本机启动真实宿主（独立数据目录和回环端口 `RELAYBOT_LISTEN` / `RELAYBOT_EXT_LISTEN`），让适配器进程通过扩展协议注册；宿主日志就是调试入口。
- 宿主发布：只做宿主二进制/Core 变更后的整包发布，由本机私有部署方案执行；仓库不包含部署配置。
- 不要因为适配器或文档改动就整包发布：先在真实宿主里完成联调再发布。

# 本地联调浏览器

- 启动用于本项目联调/自动化测试的 Edge（或 Chromium）时，必须加 `--guest` 参数，并配合独立的 `--user-data-dir` 和 `--remote-debugging-port`，避免日常配置的账号、扩展、同步数据被写入测试环境。
- 示例：`msedge.exe --guest --remote-debugging-port=9222 --user-data-dir=<项目内临时目录> about:blank`。
- 不要复用用户日常 Edge 配置目录；测试结束后可删除临时目录。
