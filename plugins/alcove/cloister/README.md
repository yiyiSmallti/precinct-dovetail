# alcove/cloister

组织功能的 Alcove 侧（Dovetail SPEC 第 5 节，验收 D4）。包里是一个 Go 边车 `bin/cloister-sidecar*`（源码 `sidecar/`、`internal/`），讲 Alcove 宿主扩展协议 v1，对接 Cloister API v1（precinct-cloister `contracts/v1/api.md`）。本包依赖 `@precinct/daily`：组织 bot 的回合在本机跑时，经 daily 边车的引擎执行。

## 第一批：已做

| 功能 | 做法 |
| --- | --- |
| 加入组织 | 设置页填服务地址和设备名，点「扫码加入组织」。边车在 `127.0.0.1` 随机端口开一次性回调，往对话视图发一张卡片，带 `/v1/access/wecom/authorize?redirect_uri=http://127.0.0.1:<端口>/cb&state=<随机>&mode=qr` 的链接。企业微信扫码后回跳到回调，边车调 `POST /v1/access/join`。也接受 `alcove://plugin/@precinct/cloister/join?code=&state=` 深链。链接 10 分钟有效，state 不符就拒绝 |
| 等待审批 | `refresh` 返回 403 `device_pending` 时，每 15 秒再试一次。批准后拿到 org_token |
| org_token | 15 分钟有效。剩不到 1 分钟时用 refresh token 换新（refresh token 每次轮换，先落盘再用）。任何调用遇到 401 就刷新后重试一次 |
| 策略 | `GET /v1/access/policy`（带 `If-None-Match`）。快照的 `rules` 原样写进 Alcove 受保护的 `policy` 设置命名空间顶层（Alcove 在这里读 `executors.local.enabled`），另加 `_snapshot{policy_version, org_id, org_user_id, issued_at}`。写这个命名空间需要 `policy_write` 能力。每次连上事件流以及收到 `policy.updated` 时同步 |
| 事件流 | `GET /v1/access/stream`（SSE），断线后带 `Last-Event-ID` 续上，退避 1 秒起翻倍，上限 30 秒。`policy.updated` 同步策略；`wipe`，以及 `device.state` 为 revoked 或 rejected 时清除本机组织数据；`bot.instance` 刷新实例列表；`bot.turn` 见下；`outbox.message` 显示在本插件的对话视图里，带按钮的显示成卡片，按钮走 `POST /v1/bot/actions/{id}`，deeplink 按钮按深链处理。`lease.changed`、`task.event` 留给第二批 |
| 对话 | 用户在本插件对话视图里输入的内容走 `POST /v1/bot/messages`，`client_msg_id` 用 Alcove 的输入 id，重投只生效一次。回复从事件流的 `outbox.message` 回来，不管 bot 当前在云端还是本机 |
| bot 实例 | 批准后列出实例，本设备没有就注册成待命实例（`POST /v1/bot/instances`）。设置页「日常助手 · 主力环境」可以在云端和本机之间切换（`.../activate`）。也接受 `alcove://plugin/@precinct/cloister/bot/activate?instance=&force=1` |
| 本机回合 | 本设备是主力环境时，bothost 把 Trigger 打包成 `bot.turn` 发过来。边车经 org link（`daily-org/1`，见下）逐条 `org.deliver` 给 daily 边车。Trigger 改写成 `source: org`（`wecom` 保持不变），`threads[].source` 同步改写，原来源记在 `meta.cloisterSource`，回合 id 记在 `meta.turnId` 和 `channel.address.turnId`。引擎的回复（`org.send`）先恢复 channel 的原来源、去掉这两个地址键，立刻 `POST /v1/bot/outbox`（不带 turn_id），用户马上就能看到。daily 报 `org.turn_done`，或者最后一条投递后 10 分钟内没有报，就带 turn_id 再投一次本回合的全部消息，以此关闭回合；消息 id 保证重复投递无害。回合被切换取消（409），或者本机已不是主力环境（403）时直接丢弃 |
| 退出与清除 | 「退出组织」先调 `POST /v1/access/leave`，再清除本机数据。远程 `wipe`、refresh 返回 401 `revoked` 时同样清除。目前清除的是：成员身份与 refresh token、`policy` 命名空间（写成 null，本机执行恢复默认）、未完成回合、卡片。完成后在对话视图留一条说明 |

### org link（daily-org/1）

和 Dovetail 线程约定（Charter `docs/protocols.md` 会补这一节），daily 一侧见 `plugins/alcove/daily`。

- daily 边车监听，每次启动重写 `<Alcove 数据目录>/bot/org-link.json`（0600，`{endpoint, token}`）。本边车每 2 秒看一次这个文件，有就连，文件变了（daily 重启）就重连。
- 首帧是 `org.hello {protocol: "daily-org/1", token}`，紧接着发 `org.primary {active}`。
- cloister → daily：`org.deliver {trigger, turn_id}` 返回 `{accepted, duplicate}`；`org.primary {active}`；`org.fired {id, at}`。
- daily → cloister：`org.send {message, turn_id}`，送到 Cloister 后才应答，失败时回 -32020 让 daily 重试；`org.turn_done {turn_id}`。
- 在 bot 工作区同步做出来之前，`org.primary` 总是发 `active: true`。原因是本机建的日程只有本机知道，云端不知道；如果发 false，这些提醒就没人触发了。同步上线后改成按租约发真实状态。
- `org.fired` 目前不发。云端触发的提醒 id 是哈希，本机推不出 `id@at`；而且同步上线前，云端建的日程本机根本不知道，不会重复触发。

### 已知缺口

- 本机建的日程只在本机触发：bot 切回云端、或本机离线时，这些提醒不会从云端发出。要等 bot 工作区同步（sync 的 bot 变更流）。
- bothost 离线提示里的「切回云端」链接是 `alcove://bot/activate?...`，不是 `alcove://plugin/...`，Alcove 不会转给插件。要么 bothost 改链接，要么 Alcove 加路由。
- refresh token 存在 `<Alcove 数据目录>/cloister/state.json`（0600），没放进系统凭据库。原因是 Alcove 只给插件凭据引用，`keychain.resolveForRuntime` 还没开放，边车读不回明文。开放后迁过去。

## 第二批：未做

组织工作区（AES-GCM 组织密钥加解密，退出后不可读）、同步与租约、主力环境切换的完整 UI、云端任务派发、`local_task_request` 确认卡、企业微信深链。

## 目录与状态

- 状态：`<Alcove 数据目录>/cloister/state.json`（0600，整文件原子替换），内容包括服务地址、设备名、成员身份、refresh token、策略版本、事件流游标、本设备实例 id、未完成回合、最近关闭的回合（防重放）、卡片。数据目录的解析和 daily 边车一致，`ALCOVE_DATA_DIR` 可以改。
- 环境变量：`PRECINCT_CLOISTER_URL` 是默认服务地址（用户没填时用）；`PRECINCT_CLOISTER_BOT_URL` 让 `/v1/bot/*` 走另一个地址（测试用，access 和 bothost 分开时）；`PRECINCT_CLOISTER_PENDING_POLL`、`PRECINCT_CLOISTER_TURN_TIMEOUT`（Go 时长）用来缩短 e2e。

## 构建与测试

```
plugins/alcove/cloister/build.sh        # bin/：Windows exe、macOS 通用二进制（arm64+amd64）、Linux（只给 e2e）
go test ./plugins/alcove/cloister/...   # 对假 Alcove、假 Cloister、假 daily 边车
```

`internal/core/real_test.go` 对真 Cloister 服务跑：加入、批准、策略、实例、本机回合、退出。设了 `CLOISTER_E2E_ACCESS`、`CLOISTER_E2E_BOT`、`CLOISTER_E2E_ADMIN` 才跑，这三个由 precinct-cloister 的 e2e 环境（`startCloud`，带 bothost）提供。
