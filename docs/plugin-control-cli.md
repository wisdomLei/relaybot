# 本机插件控制 CLI（`relaybot ctl`）

`relaybot ctl` 是宿主可执行文件的一个子命令，用来在本机终端查看和操作已安装插件
的进程。它不启动新宿主，也不替代管理面板：CLI 只是正在运行的宿主的本地客户端，
通过宿主监听端口上的 `/ctl/v1` JSON 接口工作。

面板的路由、页面与模板不受影响；两者共用监听端口，但鉴权完全独立——面板使用
浏览器会话 Cookie，CLI 使用独立的本机令牌文件。

## 入口

Windows 发行包：

```powershell
.\RelayBot.exe ctl plugin list
```

Linux 发行包或源码构建：

```bash
./relaybot ctl plugin list
```

前提：宿主（host）正在运行。CLI 从数据目录读取 `runtime.json` 得到实际监听地址，
再读取令牌文件完成鉴权。没有 `runtime.json` 表示宿主未运行。

### Windows 下把输出重定向到文件

Windows 发行 exe 是 GUI 子系统程序（构建时 `-H windowsgui`），双击不会弹出控制台。
交互式运行时 CLI 会附着到父控制台（`AttachConsole`），输出照常显示；但 PowerShell
不等待 GUI 子系统进程，下面两种写法会拿到空文件，且不报错：

```powershell
.\RelayBot.exe ctl --json plugin list > out.json   # 不要这样写
$out = & .\RelayBot.exe ctl --json plugin list     # 也不要用变量捕获
```

需要把输出写入文件时，用 `cmd /c`（子进程直接持有文件句柄）或 `Start-Process`：

```powershell
cmd /c "RelayBot.exe ctl --json plugin list > out.json"

Start-Process .\RelayBot.exe -ArgumentList 'ctl','--json','plugin','list' -NoNewWindow -Wait -RedirectStandardOutput out.json
```

管道给下一个命令不受影响，例如 `.\RelayBot.exe ctl plugin logs demo | Set-Content demo.log`。
Linux/macOS 发行包没有这个限制，`>` 与 `$()` 均可用。

## 命令

| 命令 | 说明 |
| --- | --- |
| `relaybot ctl plugin list` | 列出所有已安装插件及其进程状态 |
| `relaybot ctl plugin status <id>` | 查看一个插件的安装记录与进程状态 |
| `relaybot ctl plugin start <id>` | 启动插件；已在运行时不再调用 runner |
| `relaybot ctl plugin stop <id>` | 停止插件；已停止时不再调用 runner |
| `relaybot ctl plugin restart <id>` | 重启插件；未运行时等价于 `start` |
| `relaybot ctl plugin logs <id> [--tail N]` | 输出插件最近 N 行日志 |

`--tail` 默认 200，取值夹在 1..2000。

### 全局参数

全局参数可以出现在子命令前后：

| 参数 | 说明 |
| --- | --- |
| `--config <path>` | 指定 `relaybot.json`，与宿主 `--config` 语义一致 |
| `--data-dir <path>` | 覆盖数据目录；优先于 `--config` 里的 `data_dir` 与 `RELAYBOT_DATA_DIR` |
| `--json` | 成功时输出宿主返回的 JSON；失败时输出 JSON 错误信封 |

示例：

```bash
relaybot ctl --data-dir /opt/relaybot/data plugin list
relaybot ctl plugin logs demo --tail 500 --json
```

## 退出码

| 退出码 | 含义 |
| --- | --- |
| 0 | 成功 |
| 1 | 本地用法错误（缺插件 ID、未知子命令、未知参数、`--tail` 非整数等） |
| 2 | 宿主未运行或不可达（没有 `runtime.json`、连接被拒、超时） |
| 3 | 鉴权失败（令牌文件缺失或为空、宿主返回 401/403） |
| 4 | 宿主拒绝了请求（404/405/409/5xx、控制接口版本不匹配） |

`--json` 失败时，stderr 输出：

```json
{ "error": { "code": "not_found", "message": "plugin \"demo\" is not installed" } }
```

错误码固定为 `bad_request`、`unauthorized`、`forbidden`、`not_found`、
`runner_unavailable`、`internal`；客户端连接失败时使用 `unreachable`。

## JSON 输出

不带 `--json` 时，`list` / `status` / `start` / `stop` / `restart` 每个插件输出
一行可读摘要（id、版本、`running pid=N` 或 `stopped`、入口文件）；`logs` 原样输出
日志文本。

带 `--json` 时输出宿主响应。主要形状：

`GET /ctl/v1/ping`

```json
{
  "version": "1",
  "pid": 1234,
  "listen": "127.0.0.1:8090",
  "startedAt": "2026-12-09T10:00:00Z",
  "panelVersion": "1.2.4"
}
```

`GET /ctl/v1/plugins` 与 `GET /ctl/v1/plugins/{id}`

```json
{
  "runnerConfigured": true,
  "plugins": [
    {
      "pluginId": "demo",
      "displayName": "示例插件",
      "version": "1.0.0",
      "runtime": "script",
      "autostart": true,
      "installedAt": "2026-12-01T10:00:00Z",
      "entry": "index.js",
      "executableHash": "…",
      "packageHash": "…",
      "registered": true,
      "running": true,
      "pid": 4321,
      "startedAt": "2026-12-09T09:59:00Z",
      "exitCode": null,
      "exitedAt": "0001-01-01T00:00:00Z"
    }
  ]
}
```

`status` 只返回单个对象（没有 `runnerConfigured` / `plugins` 包装）。`registered`
表示插件会话当前已通过扩展协议注册；`running` 来自 runner。runner 未配置时整表
仍可列出安装记录，每项带 `"statusError": "runner is not configured"`；单个插件的
状态查询失败只在该项带 `statusError`。

`GET /ctl/v1/plugins/{id}/logs?tail=N`

```json
{ "pluginId": "demo", "tail": 200, "log": "…原文…" }
```

`start` / `stop` / `restart` 成功后返回动作执行后的单个插件对象。

## 令牌文件与轮换

宿主启动时在数据目录生成控制令牌：

```text
<DataDir>/secrets/ctl.token
```

文件权限为 `0600`，Windows 上还会收紧 ACL，仅当前用户可读。令牌值不写入
`relaybot.json`、日志或审计。生成失败时宿主观感不变，只是 `/ctl` 整组返回 404，
CLI 会以退出码 3 提示令牌文件缺失。

轮换：删除该文件并重启宿主即可生成新令牌。旧令牌随即失效。

## 安全限制

- 只接受回环（loopback）来源：`RemoteAddr` 必须是 127.0.0.1 / ::1 等本机地址。
  不使用也不信任 `X-Forwarded-For`、`X-Real-IP`。
- 带任何 `Origin` 请求头的请求一律 403，浏览器页面无法调用该接口。
- 必须携带 `Authorization: Bearer <token>`；缺失或不匹配返回 401。
- 插件 ID 先按 `^[a-z0-9][a-z0-9._-]{1,63}$` 校验，不合法直接 400，不进入存储或
  runner。

## 幂等与并发

- `start`：已在运行则不调用 runner，直接返回当前状态。
- `stop`：已停止则不调用 runner，直接返回 `running=false` 的状态。
- `restart`：未运行时等价于 `start`。
- 同一个插件 ID 的生命周期动作串行执行；不同插件可以并行。
- 每次成功的动作写入审计：actor `ctl:local`，action `plugin.start` /
  `plugin.stop` / `plugin.restart`，detail 形如 `loopback pid=4321`（CLI 传入的
  进程号，只作为提示；格式不合法时记为 `pid=unknown`）。

## 日志的敏感性

`plugin logs` 返回 runner 保存的插件标准输出/错误原文，可能包含业务数据、账号
标识或调试信息。它只在本机回环地址 + 有效令牌下可取；不要把它转发到外部服务或
公开渠道。
