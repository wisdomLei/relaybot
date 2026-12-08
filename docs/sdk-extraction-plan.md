# 公开 SDK 抽离设计（设计稿，未落地）

状态：2026-12-06 草稿，供项目负责人评审。**本轮只做设计，不改代码。**
输入：`relaybot-plugins/docs/public-api.md`（cb20e80）、宿主当前工作树、适配器仓库现状、
C-002 最新提交 `feba9b6`（脚本错误码、semver、契约文档已落地）。

## 1. 结论摘要

1. 新建**嵌套模块** `sdk/`，把现有三个顶层包原样迁入：
   `channel` → `sdk/channel`，`channel/protocol` → `sdk/channel/protocol`，
   `channel/extension` → `sdk/channel/extension`。包名不变，适配器与宿主的标识符
   零改动，迁移只是 import 前缀替换。
2. 最终 module path 定为 `github.com/wisdomLei/relaybot/sdk`（随 monorepo 的宿主
   module 路径 + `/sdk`）。**必须在打第一个 tag 之前定死**，之后改名对所有第三方
   都是破坏性变更。
3. 依赖方向：宿主 module `require` SDK（本地用 `replace ./sdk` / go.work），SDK 的
   `go.mod` 不依赖宿主任何包。现在三个包本来就不 import 宿主内部包，方向调整是纯
   模块边界工作，不需要重构代码。
4. 两个官方适配器现在只 import 这三个包（21 个文件），改造后可以做到只依赖公开
   SDK；但它们目前依赖 `go.work` 才能编译（`go.mod` 没有 `require relaybot`），
   这是迁移时必须一并修掉的隐患。
5. 插件侧 JS 运行时保持宿主内部；SDK 里增加 `sdk/plugin/` 资产包：TypeScript
   声明、`plugin.json` / manifest JSON Schema、由 Go 常量生成的配额常量、以及
   指向契约文档的入口。不放任何可执行 JS 运行时。
6. 版本：SDK 独立 semver（`sdk/v0.x.y` tag），宿主锁版本；兼容性以扩展协议
   `relaybot.ext/v1` 为准，不要求宿主与 SDK 版本号一致。废弃流程沿用
   `relaybot.version` 别名的先例：先加别名/双写一个里程碑，再在下一个 major 删除。

## 2. 现状事实（本设计的依据）

- `go.work` 只包含三个 module：`relaybot`、`relaybot-adapters`、`relaybot-plugins`。
  三个 `go.mod` 的 module path 都是本地名（`relaybot` 等），都不可被 `go get`。
- 宿主侧引用：
  - `relaybot/channel`：54 个文件（不含 channel 自身）；
  - `relaybot/channel/protocol`：26 个文件；
  - `relaybot/channel/extension`：3 个文件；
  - 合计去重后 62 个宿主文件，另有 `channel` 目录内 8 个文件。
- `channel/`、`channel/protocol/`、`channel/extension/` 三个包**没有** import 任何
  `relaybot/internal/...`；依赖方向本来就是 internal → channel → 标准库。因此迁出
  不需要拆类型或解环，只需要移动目录并改 import path。
- 适配器引用：`relaybot-adapters` 共 21 个文件、32 行 import 上述三个包（两个适配器
  主体与 `names` 11 个文件、两个 `cmd` 入口及测试 6 个、`internal/extsession`
  4 个），没有任何 `relaybot/internal/...` 或其它 `relaybot/` 包引用。
  `relaybot-adapters/go.mod` 没有 `require relaybot`，完全靠 go.work 解析。
- 插件仓库只有 `probe`、`qqprobe` 两个 Go 探针 import `channel/extension` /
  `channel/protocol`；JS 插件运行在 runner 内，不 import 宿主 Go 包。
- C-002 已让以下内容进入“稳定面”，SDK 可以直接暴露：脚本 `err.code` 固定集合、
  `version` 强制 semver、settings schema 子集与结构上限、`ctx.body` 保留触发词。
  `public-api.md` 中对应的“暂定/待宿主实现”标记需要插件线在 SDK 落地后改为“稳定”。

## 3. 目标与非目标

目标：

- 第三方能用**一个可获取的 Go module** 编写适配器，不依赖宿主仓库或 go.work。
- 宿主内部包可以自由使用 SDK 类型，SDK 永远不反向依赖宿主。
- 插件作者的公开资产（类型、schema、常量、文档）与 SDK 同版本发布。
- 为 monorepo 合并预留路径：合并时只动目录和 go.work，不再改 module path。

非目标（本轮及第一阶段不做）：

- 不迁 `internal/jsonschema`、`internal/pluginpkg`、`internal/pluginruntime`、
  `internal/pluginrunner`、`internal/scriptplugin` 等宿主实现。
- 不改变扩展协议 wire 格式、注册/心跳/SSE 语义。
- 不把 JS 解释器（goja）或 runner 打成公开依赖。
- 不为进程插件提供额外的 Go 运行时 SDK；进程插件继续用扩展协议 + SDK 客户端。

## 4. 模块与包划分

### 4.1 推荐布局

```text
relaybot/                      # 宿主 module：github.com/wisdomLei/relaybot
├── go.mod
├── sdk/                       # 嵌套 module：github.com/wisdomLei/relaybot/sdk
│   ├── go.mod
│   ├── channel/               # 包名 channel，原样迁入（types.go、blob.go）
│   │   ├── protocol/          # 包名 protocol（frame/manifest/model）
│   │   └── extension/         # 包名 extension（client：Register/Run/各 Handler）
│   └── plugin/                # 插件作者资产（非 Go 运行时）
│       ├── relaybot.d.ts
│       ├── schemas/plugin.schema.json
│       ├── schemas/manifest.schema.json
│       ├── limits.json        # 由宿主常量生成，CI 校验
│       └── README.md          # 指向契约文档的入口
├── internal/...               # 宿主实现，import SDK
├── cmd/...
└── docs/...
```

保留 `channel/...` 相对路径的理由：宿主 62 个文件、适配器 21 个文件里都是
`channel.Event`、`protocol.Manifest` 这类标识符；只替换 import path 可以把风险控制
在“机械替换”，避免把几百处 `channel.` 改成新包名。公开命名略长，但换来一次到位、
可回滚的迁移。若以后想要 `sdk.Event` 这类更短的名字，只能在 v2 做，因此现在就要接受
`<sdk>/channel` 这个形态。

### 4.2 迁出 / 保留清单

| 内容 | 去向 | 理由 |
|---|---|---|
| `channel/types.go` 全部模型、接口、哨兵错误、`ErrBackpressure` | SDK `channel` | 适配器通信契约 |
| `channel/blob.go`（BlobStore、BlobMeta、Blob） | SDK `channel` | extension client 的 blob 端点需要 |
| `channel/protocol/*`（Frame、Manifest、Invocation、Error/Code 等） | SDK `channel/protocol` | 扩展协议 wire 契约 |
| `channel/extension/client.go`（Client/Session/Handler 接口/登录命令） | SDK `channel/extension` | 第三方适配器唯一入口 |
| `internal/engine`、`extserver`、`channelhub`、`channelstatus` | 宿主 | 实现细节；`extserver` 负责协议服务端 |
| `internal/pluginpkg`、`pluginruntime`、`scriptplugin`、`pluginrunner` | 宿主 | 安装/沙箱/托管实现 |
| `internal/jsonschema` | 宿主 | 面板与运行时共用；插件作者拿到的是 schema 文本而非 Go 实现 |
| 脚本运行时的 `ctx` 绑定、goja、GoError 细节 | 宿主 | `public-api.md` 明确列为内部 |
| 配置、日志、存储、审计格式 | 宿主 | 不是适配器契约 |

迁移后不得出现：SDK 包 import `relaybot/internal/...`、SDK `go.mod` require 宿主
module、宿主把内部类型嵌入 SDK 接口。CI 用 `go list -deps` 双向检查（见 9.2）。

### 4.3 宿主如何“反向依赖 SDK”

- 宿主 `go.mod` 增加：
  `require github.com/wisdomLei/relaybot/sdk v0.1.0`，本地开发用
  `replace github.com/wisdomLei/relaybot/sdk => ./sdk`；发布构建去掉 replace 或由
  release 脚本注入 tag 版本。
- `go.work` 增加 `use ./sdk`，方便三仓库 + SDK 同编。
- 宿主所有 `relaybot/channel...` import 改为 `github.com/wisdomLei/relaybot/sdk/channel...`。
  这是 62 个文件的机械改动；`gofmt` 后 diff 应只含 import 行。
- 方向保证：因为宿主 module 与 SDK module 不同，SDK 想 import 宿主内部包必须显式
  加 require，而 `internal/` 规则又会拒绝外部 module 引用，双保险。

## 5. 适配器侧改造

### 5.1 改动面

| 位置 | 改动 |
|---|---|
| `relaybot-adapters/go.mod` | 增加 `require .../sdk v0.1.0`；工作区内加 `replace => ../relaybot/sdk` |
| 两个适配器主体（`wechat-on-golem-adapter`、`qq-on-onebot-adapter`） | 11 个文件改 import 前缀，无逻辑改动 |
| `internal/extsession`（holder/supervisor/blob 及测试） | 4 个文件改 import 前缀；它本身是对 `extension.Session` 的封装，继续只用公开接口 |
| `cmd/wechat-on-golem-adapter`、`cmd/qq-on-onebot-adapter` | 入口与测试共 6 个文件改 import 前缀 |
| 测试 | 同上；测试里用到的 `protocol` 构造器都在公开包里 |

现有适配器只用到：`extension.Client/Register/Session.Run`、Send/Recall/Manage/
Config/Login 各 Handler、`channel.Event/Message/Conversation/...`、
`protocol.Manifest/ChannelDescriptor/Capabilities/Frame/...`。这些全部在迁出清单里，
**可以做到只依赖公开接口**。唯一现状问题是 go.mod 未声明依赖，离开 go.work 无法编译，
迁移时一并修正。

### 5.2 验收

- 适配器仓库内 `grep -rn '"relaybot/'` 为空（测试也算）。
- `GOWORK=off go build ./...` 在“只有 relaybot-adapters + sdk（replace 到本地
  sdk）”的环境下通过，证明不再依赖宿主其余代码。
- `go test ./...` 通过；两个适配器各做一次真实宿主联调：Register → 收发一条消息 →
  提交一条事件（可用现有脚本）。
- 适配器发布脚本改为按 SDK tag 构建，不再要求 clone 宿主仓库。

## 6. 插件侧：SDK 里放什么

JS 运行时（`internal/scriptplugin`、runner）保持宿主内部，SDK 只承载“作者资产”：

| 资产 | 内容 | 维护方式 |
|---|---|---|
| `relaybot.d.ts` | 全局 `relaybot`、`ctx` 字段与方法、`onMessage/onRecall/onTool/onConfig`、`err.code` 联合类型（C-002 六值） | 手写；CI 用样例 `tsc --noEmit` |
| `schemas/plugin.schema.json` | `plugin.json` 字段、limits/permissions、semver 约束 | 从契约文档与 Go 结构体生成或人工同步，CI 校验必填项 |
| `schemas/manifest.schema.json` | 扩展协议清单（进程插件/脚本插件注册用） | 同上 |
| `limits.json` | 超时、响应上限、存储配额、键长、队列深度、设置上限、schema 关键字集合 | **由宿主 Go 常量生成**（`go generate` + CI diff），避免两处漂移 |
| `README.md` / `prompt.md` | 给作者与 AI 的一页式入口：最小示例、错误码、配额、指向完整契约 | 完整契约仍以 `docs/plugin-contract.md` 为单一事实源；SDK 发布物里放快照 |

是否放 prompt：放。第三方/AI 作者需要一个版本化的“怎么写插件”入口；内容从
`docs/plugin-contract.md` 精简生成，标注对应 SDK 版本与协议版本。运行时不读取这些
文件，避免成为第二套规范。

不放进 SDK 的：goja、runner、`ctx` 的 Go 实现、`GoError` 名称、异常文本格式、
存储文件布局、审计格式。

## 7. 版本与兼容

### 7.1 版本号

- SDK 用独立 semver，tag 形如 `sdk/v0.1.0`、`sdk/v0.2.0`；宿主 module 用自己的
  `v...` tag，两者互不绑定。
- 宿主 `go.mod` 锁定精确 SDK 版本；宿主二进制不要求适配器使用同一 SDK 版本。
- 第三方按 **SDK 版本** 编译：`go get github.com/wisdomLei/relaybot/sdk@v0.1.0`。
  运行时兼容性由扩展协议版本决定，不由 SDK 版本决定。

### 7.2 兼容规则

- `relaybot.ext/v1` 期间：SDK 只能加字段/加方法（Go 接口新增方法也算破坏，需走
  major）；宿主必须容忍未知 JSON 字段（现状 `encoding/json` 默认行为，注册校验
  不拒绝未知顶层字段）。
- 需要宿主配合的新能力：先发宿主，再发 SDK minor，并在 SDK 文档写“最低宿主版本”。
- 废弃流程（沿用 `relaybot.version` 先例）：
  1. minor 版本加新名字，旧名字保留为同值别名并在文档标注 deprecated；
  2. 至少一个里程碑内宿主同时接受新旧两种行为；
  3. 下一个 major 删除旧名字；wire 层破坏必须走协议 v2（注册返回 426）。
- SDK v1.0 的触发条件：扩展协议 v1 冻结 + 公开面清单评审通过；在此之前保持 v0.x，
  允许 minor 内做小范围调整。

## 8. 迁移步骤与验收（每步一个可回滚提交）

| 步骤 | 内容 | 验收 |
|---|---|---|
| 0. 决策 | 项目负责人定 module path（见 10）、是否嵌套 module、SDK 首发版本 | 记录在变更单；后续步骤不再改路径 |
| 1. 宿主先出接口 | 新建 `sdk/` module；`git mv` 三个包；`go.work` 加 `./sdk`；宿主 62 个文件改 import；宿主 `go.mod` 加 require+replace | `git diff` 仅移动文件与 import 行；`gofmt`、`go vet ./...`、`go test ./...` 全绿；宿主二进制冒烟启动 |
| 2. 方向校验 | 加 CI 检查：SDK `go list -deps` 不含宿主；`GOWORK=off` 下宿主可只用本地 replace 构建 | 两条 CI 任务通过 |
| 3. 适配器改依赖 | 适配器 21 个文件改 import；go.mod 加 require+replace；去掉对 go.work 的隐式依赖 | 5.2 的验收全部通过；两个适配器真实联调 |
| 4. 删内部直连 | 适配器/插件仓库 CI 强制 `GOWORK=off`；清理发布脚本里的宿主路径假设 | 干净环境只有 SDK 也能构建适配器 |
| 5. 插件资产 | 增加 `sdk/plugin/` 的 d.ts、schema、limits 生成与文档快照 | 样例插件通过 `tsc`；limits 生成物与 Go 常量 diff 为空 |
| 6. 首发与锁定 | 打 `sdk/v0.1.0`；宿主与适配器锁版本；第三方样例仓库按 tag 编译 | 全新目录 `go get` 编译通过；宿主集成测试通过 |
| 7. monorepo 合并（后续） | 把 adapters/plugins 目录并入 monorepo；go.work 调整；module path 不变 | 全仓构建/测试/发布脚本通过 |

顺序性原则：**宿主先出接口**（1–2），**适配器再改依赖**（3），**最后删除内部直连
与 go.work 兜底**（4）。任何一步失败都可以停在当前状态：step 1 后宿主已可独立发布，
step 3 后适配器仍能用旧 workspace 构建，直到 step 4 才真正切断。

## 9. 与 monorepo 的关系

- 合并后结构（建议）：

```text
<repo>/                 # module github.com/<org>/<repo>        （宿主）
  sdk/                  # module github.com/<org>/<repo>/sdk    （公开）
  adapters/             # 保留独立 module（已定）
  plugins/
  go.work
```

- module path 定法：**宿主 module path + `/sdk`**。宿主 module path 为
  `github.com/wisdomLei/relaybot`，于是 SDK 是 `github.com/wisdomLei/relaybot/sdk`。
  若最终 GitHub org/repo 不是这个，替换前缀即可，但必须在第一个 tag 前确定。
- 嵌套 module 而非单 module 子目录：单 module 方案下第三方 `go get` SDK 会连带拉入
  宿主依赖（goja、SQLite 等），且能把 `internal/` 以外的宿主实现都 import 进来；
  嵌套 module 才能把公开面真正锁死。
- tag 方案：宿主 `v1.2.3`，SDK `sdk/v0.1.0`（Go 嵌套 module 约定）。CI 分别打包；
  宿主 release 记录所用 SDK tag。
- go.work 只服务于本地多 module 开发；发布与第三方编译不依赖它。merge 后仍然保留
  `go.work`，但 CI 增加 `GOWORK=off` 的“纯净构建”矩阵。

## 10. 风险

| 风险 | 影响 | 缓解 |
|---|---|---|
| module path 选错/后改 | 所有第三方 import 失效 | 决策前不 tag；文档与样例先按最终路径写 |
| 62 个宿主文件 + 21 个适配器文件 import 改写 | 机械冲突、漏改 | 一次提交内完成；`go build ./...` 强制暴露漏改；diff 评审只看 import 行 |
| go.work/replace/嵌套 module 的构建陷阱（sum、tag 解析） | CI 与第三方构建不一致 | 发布前用全新临时目录 `go get` 验证；CI 双模式（workspace / GOWORK=off） |
| 适配器测试依赖宿主私有行为 | 迁出后行为漂移 | 迁移前先跑现有联调脚本做基线；SDK 只做路径变更，不改逻辑 |
| `limits.json`/d.ts 与宿主漂移 | 作者按错规范开发 | Go 常量生成 + CI diff；契约文档单一事实源 |
| 进程插件（非 JS）也在用扩展协议 | 它们同样需要 SDK 依赖 | 同一 SDK 覆盖；进程插件只是不用 `sdk/plugin` 资产 |
| 工作区已有大量未提交改动 | 迁移 diff 与在途工作冲突 | 迁移前约定冻结窗口；分步提交，SDK 移动单独一个提交 |
| `public-api.md` 的稳定性标记落后于 C-002 | 作者看到过期信息 | SDK 首发时同步更新标记；设计文档记录 C-002 已落地 |

## 11. 工作量估算

| 步骤 | 人日（含自测） |
|---|---|
| 0 决策 + 变更单 | 0.25 |
| 1 宿主迁包与 import 改写 | 1.0–1.5 |
| 2 方向校验与 CI | 0.5 |
| 3 适配器改造与联调 | 1.0 |
| 4 删直连、发布脚本 | 0.5 |
| 5 插件资产（d.ts/schema/生成/样例） | 1.5–2.0 |
| 6 首发 tag、第三方样例、宿主锁定 | 1.0 |
| 7 monorepo 合并（可另立变更单） | 0.5–1.0 |
| **合计** | **约 6–8 人日**（不含评审与插件线同步文档的时间） |

风险缓冲建议 +20%；真正的未知主要在 monorepo 合并与发布流水线，不在代码迁移本身。

## 12. 待决问题（需要项目负责人拍板）

2026-12-06 项目负责人已定 2–5；1 已由 owner 定案，step 1 已按此执行。

1. **[已定]** SDK module path 的 org/repo 为 `github.com/wisdomLei/relaybot/sdk`。
   这是公开身份，改一次代价最大。
2. **[已定]** 留在宿主仓库做嵌套 module，不独立仓库；tag `sdk/v0.1.0`，与 monorepo 方案一致。
3. **[已定]** 适配器保留独立 module 并入 monorepo，不并进宿主 module；三个 module 的边界保持。
4. **[已定]** 接受 `sdk/channel/...` 长路径，换零标识符改动，迁移风险最小。
5. **[已定]** `sdk/plugin` 文档中文为主；`relaybot.d.ts` 注释用英文，类型名与运行时保持一致；不强制双语。
