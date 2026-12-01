# Project Coordination

This project may still be edited by multiple Claude Code and Codex CLI sessions.
To avoid stepping on each other:

- Look at the working tree before editing and keep changes scoped to the task.
- Do not revert or overwrite another session's unrelated uncommitted work.
- When finishing, report changed files, tests run, and remaining risks.
- 启动联调宿主时使用独立端口（`RELAYBOT_LISTEN` / `RELAYBOT_CORE_ADDR`）和独立数据目录；多个会话并行调试时复制出独立名称的可执行文件（如 `relaybot-dev.exe`），不要按 `relaybot.exe` / `golem-core.exe` 进程名批量结束进程。

# 外部文档

- Golem Core / SDK 的 HTTP 接口文档以官方为准：<https://golem.apifox.cn/llms.txt>（文档站 <https://golem.apifox.cn>）。接口快照不随本仓库分发；涉及 Core 接口（语音转文字、下载语音、消息同步等）时现查官方文档，不要凭记忆猜接口。
- 构建与发布脚本在本机 `scripts/` 目录（已 gitignore，不入库）：`build.ps1`、`build.sh`、`Makefile` 和本地部署描述。部署平台、域名、反向代理和服务名属于外部部署方案，不写进仓库文档或代码。

# 开发与发布流程

- 插件开发与调试：在本机启动真实宿主（独立数据目录和回环端口），通过控制台安装/覆盖插件后联调；宿主日志就是调试入口。开发桥已删除，不再有远程 attach 方式。
- 插件正式发布：用户确认版本后，从 relaybot 控制台「插件」页上传 zip 或 exe（写入 `data/plugins/<id>/override` 覆盖层）。
- 宿主发布：只做宿主二进制/Core 变更后的整包发布，由本机私有部署方案执行；仓库不包含部署配置。
- 不要因为插件改动就整包发布：先在真实宿主里完成插件调试，确认后再走控制台上传。

# 本地联调浏览器

- 启动用于本项目联调/自动化测试的 Edge（或 Chromium）时，必须加 `--guest` 参数，并配合独立的 `--user-data-dir` 和 `--remote-debugging-port`，避免日常配置的账号、扩展、同步数据被写入测试环境。
- 示例：`msedge.exe --guest --remote-debugging-port=9222 --user-data-dir=<项目内临时目录> about:blank`。
- 不要复用用户日常 Edge 配置目录；测试结束后可删除临时目录。
