# C-003：事件提交的可重试错误与 429 口径

状态：已实现，待三方确认
日期：2026-12-06
宿主基线：relaybot `3eecfc5` 之后（本变更未改 wire，仅客户端与文档）
影响方：适配器线（T-054 收敛函数）、插件线（SDK 资产说明）、测试线（429 断言）

## 1. 背景

测试线跑 429 整套时确认两件事：

1. 宿主对一批事件逐条 `Submit`。429 发生在第 k 条时，前 k−1 条可能已入队甚至
   落库，但响应仍是整批 429，且不告诉扩展接受到了哪里。因此「429 整批不入库」
   不能作为断言；「本批未确认」才是准确语义。
2. `extension.Client.SubmitEvents` 遇到 429 只返回文本错误
   （`extension: submit events failed: HTTP 429: …`），
   `errors.Is(err, channel.ErrRateLimited)` 为 false，适配器只能匹配 HTTP 文本。

## 2. 变更

### 2.1 语义口径（文档，无 wire 变化）

- 429 的含义是**本批未确认**，不是「整批未入库」：前缀可能已被接受，宿主不会
  告诉扩展接受位置。
- 扩展必须**整批重试**；去重键是 `(adapterId, event.id)`，因此整批重试是安全
  且要求的做法，已接受条目会被安全跳过。
- 断言应写成「不会全部入库 + 整批重试后每条恰好一行」，不能断言整批未落库。

已写入 `docs/extension-protocol.md` §6「背压 / 批量语义」。

### 2.2 类型化错误（公开 Go API）

`channel/extension` 的 `Session.SubmitEvents` 在以下情况返回
`*extension.RetryableError`：

| 情况 | `errors.Is` 匹配 | 字段 |
|---|---|---|
| HTTP 429 | `channel.ErrRateLimited` | `StatusCode=429`；`RetryAfter`、`RetryAt` 取 `Retry-After` |
| HTTP 5xx（含 503「未就绪」） | `channel.ErrUnavailable` | `StatusCode=5xx`；无 `Retry-After` 时 hint 为零 |
| 传输失败（无响应） | `channel.ErrUnavailable` | `StatusCode=0`；底层原因也可用 `errors.Is` 命中 |
| 调用方 ctx 已取消/超时 | 不包装 | 原样返回 `context.Canceled` / `DeadlineExceeded` |
| 400/401/404 等校验失败 | 不包装 | 保留文本错误，不可重试 |

字段语义：

- `RetryAfter time.Duration`：从收到响应起算的等待时长。宿主当前发
  `Retry-After: 1`（秒）；客户端同时接受秒数与 HTTP-date。没有可用的头时为零，
  适配器自行退避。
- `RetryAt time.Time`：同一提示的绝对时间；无提示时为零值。
- `StatusCode`、`Body`（截断 32 KiB）、`Action` 供日志与诊断。

代码：`channel/extension/retry.go`；测试：`channel/extension/retry_test.go`。

## 3. 兼容性

- 未改 wire 格式、状态码、`Retry-After` 取值。
- 新增导出类型 `RetryableError`；未导出符号不变。
- 行为变化只在 `SubmitEvents` 的错误值：原来只能看文本，现在同时可用
  `errors.Is` / `errors.As`；429 的错误文本新增
  `(rate limited or backpressure)` 与 `retry after …` 字样。
- 其它客户端方法（`Register`、`CallHost`、blob、`Unregister`）未改，仍返回原
  文本错误。本变更**不覆盖**这些方法；后续统一时另立变更单（C-00x），不要
  认为它们已经类型化。

## 4. 适配器线改动

1. 把「是否重试」收敛到一个函数：`errors.Is(err, channel.ErrRateLimited) ||
   errors.Is(err, channel.ErrUnavailable)`。
2. 退避优先用 `errors.As(err, &retryable)` 后的 `RetryAfter` / `RetryAt`，没有
   提示时用自身指数退避。
3. 重试时整批重发，不要只发后缀；保留既有 `(adapterId, event.id)` 去重依赖。
4. 不要匹配错误文本。之前按 `HTTP 429` 文本判断的代码需要迁移。

## 5. 测试线验收

- 429 返回 `*RetryableError`，`errors.Is` 命中 `ErrRateLimited` 且不命中
  `ErrUnavailable`；`RetryAfter` 约等于 `Retry-After`。
- 503/500 命中 `ErrUnavailable`；400 不可重试；连接失败可重试；ctx 取消不可重试。
- 429 后整批重试落库仍每条恰好一行（现有去重用例不变）。
- 断言按「不会全部入库 + 重试后每条恰好一行」，不用「整批不入库」。

## 6. 回退

回退本变更只需把 `SubmitEvents` 的错误构造改回 `checkResponse`；wire 与宿主
行为不受影响，适配器按文本判断的旧代码仍可工作。
