# `daily-tools` 宿主接口 v1

版本 1.1.0-draft · 2026-11-30 · 定义方：Dovetail · 使用方：Alcove `daily` 边车（Go）、Cloister bot 宿主（TS）、测试用 stdin 宿主

本文是 `daily-tools` 引擎与它的宿主之间唯一的线协议。宿主是常驻的薄进程（接 Source、程序化过滤、定时器、投递、拉起引擎）；引擎是跑在 daily 回合进程（`dsh --profile daily`）里的 dsh bundle，按需拉起、空闲退出。机读定义见 [`protocol/host-interface.schema.json`](protocol/host-interface.schema.json)，TS 类型见 [`protocol/types.ts`](protocol/types.ts)，可运行的假宿主与假引擎见 [`conformance/`](conformance/)。

## 1. 为什么不走 dsh 的 SDK JSON-RPC

dsh 的 `dsh-sdk-jsonrpc-server`（`@deepseek-ai/dsh-sdk-app`，0.2.1-rc.5）方法集固定（`initialize`、`session/*`、`shutdown`），bundle 不能往上挂自定义方法。所以 `source.deliver`、`channel.send` 不能是 dsh stdio 上的方法。本协议是引擎自己开的一条独立连接，dsh 的 stdio 照旧归 dsh。

## 2. 传输与生命周期

- 宿主是服务端，引擎是客户端。宿主常驻，引擎随回合进程启停，所以由引擎连宿主。
- 连接：本机流式 IPC。Windows 用命名管道（`\\.\pipe\<名>`，ACL 只给当前用户），其它平台用 Unix 域套接字（权限 0600）。macOS 的套接字路径上限是 104 字节（Linux 108），宿主应把套接字放在短路径下（如 `$TMPDIR`），不要放进 `~/Library/Application Support/...` 这类长目录。宿主拉起引擎时经环境变量传：
  - `DAILY_TOOLS_HOST`：端点地址（管道名或套接字路径）。
  - `DAILY_TOOLS_HOST_TOKEN`：本次拉起的一次性令牌，引擎在 `host.hello` 里回传；宿主不认就断开。
  - 两个变量都不存在时，引擎只加载工具、不连宿主（便于 `--dump-config` 校验 profile）。
- 帧：JSON-RPC 2.0，UTF-8，一行一帧（`\n` 分隔，帧内不得有裸换行）。双向：两端都可以发请求、通知与响应。
- 拉起：宿主执行 `dsh --profile daily`，cwd = bot 工作区目录（引擎的 `stateDir`，SQLite 在这里），带上两个环境变量。Alcove 经 `runtime` RPC 拉起，Cloister 在 `daily` 档位容器里拉起；dsh 自己的 stdio 由宿主持有，本协议不使用它。
- 一个宿主同一 bot 工作区同一时刻只接受一条引擎连接；第二条连接 `host.hello` 返回错误 `-32010 already_attached`。
- 退出：只有宿主能让引擎退出（`engine.idle`，退出码 0），见 4.2。连接意外断开或握手失败时，引擎停止接受新工作、把未完成 Effect 落库后以退出码 1 退出；宿主把断开当作引擎已退出，下次有工作再拉起。引擎只在答 `engine.idle` 时给稍后重试的 Effect 定唤醒，所以一个握手成功、却没经 `engine.idle` 就断开的引擎（崩了，或宿主自己重启）可能留着没人管的重试：宿主应当再拉起它一次（Alcove `daily` 边车这样做，连续失败几次后不再为此单独拉起）。

```
宿主                                         引擎（daily 回合进程内）
 │  拉起 dsh --profile daily (cwd=bot 工作区, DAILY_TOOLS_HOST*)
 │ ◀──────── host.hello {protocol, token, engine} ─────│ 启动恢复完成后
 │ ───────── result {host, capabilities} ─────────────▶│
 │ ◀──────── schedule.sync {schedules[]} ──────────────│ 全量对账
 │ ◀──────── memory.sync {memories[]} ─────────────────│ 声明 memory 时；记忆每次变化后再发
 │ ◀──────── todo.sync {todos[]} ──────────────────────│ 声明 todo 时；待办每次变化后再发
 │ ───────── source.deliver {trigger} ────────────────▶│ 重放积压 Trigger
 │ ◀──────── channel.send {message} ───────────────────│ Outbox 投递（含重启前未发）
 │ ◀──────── task.launch {...} ────────────────────────│ 引擎发起本机任务
 │ ───────── task.update {...} ───────────────────────▶│ worker 报告
 │ ───────── schedule.fired {id, at} ─────────────────▶│ 到点已由宿主处理（含引擎不在时的补发）
 │ ───────── engine.idle {} ──────────────────────────▶│ 宿主判定空闲
 │ ◀──────── result {quiescent: true} ─────────────────│ 引擎落库后退出
```

## 3. 握手

`host.hello`（引擎 → 宿主，请求）

| 参数 | 类型 | 说明 |
| --- | --- | --- |
| `protocol` | string | `"daily-tools-host/1"`。主版本不同宿主返回 `-32011 protocol_mismatch`，`data.supported` 列出宿主支持的版本 |
| `token` | string | `DAILY_TOOLS_HOST_TOKEN` 的值 |
| `engine` | `{ version, schemaVersion }` | `daily-tools` 包版本；引擎 SQLite schema 版本（整数） |
| `replica` | `{ applied }`，可选 | 引擎已回放到的变更流位置（没开过复制时为 0），见 4.3。不复制的宿主忽略 |

结果：

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `host` | `{ name, version }` | 例如 `{ "name": "alcove-daily", "version": "0.1.0" }` |
| `mode` | `"personal" \| "org"` | 组织模式下引擎期待 `platform-core` 已注入 `task.launch(cloud)` 与 org-tools |
| `capabilities` | string[] | 宿主实现了哪些可选方法：`task.local`（本机拉起 worker）、`task.project`（派工到 Cloister 项目云 Worker）、`schedule`（宿主侧定时器）、`memory`（宿主展示记忆并让人删除）、`todo`（宿主展示待办并让人增删、勾选）、`tidy`（宿主留整理记录与技能草稿）、`learn`（宿主替人管理学到的工作偏好，并问人收不收人设与定时任务建议，见 4.2 `profile.sync`；只在 `mode` 为 `personal` 时生效）、`decisions`（宿主展示引擎的每条 Decision，见 4.2 `decision.recorded`）。缺 `schedule` 时引擎拒绝 `schedule_create` 工具调用 |
| `now` | string | 宿主时钟（ISO 8601），引擎只用来记偏差日志 |
| `acceptMode` | `"off" \| "observe" \| "auto"`，可选 | 宿主允许的最高接受模式（架构 5.2）。设了 `DAILY_TOOLS_HOST` 的引擎在收到这个答复之前不评估任何东西（和"暂停处理"一样：Trigger 照常记下来，等答复到了再判断），所以宿主应尽快应答握手。引擎按它与自己设置里的较低者工作：人设的是 `auto`、宿主给 `observe` 时，推断出来的候选只记"本来会接受"，不会真的接受；人设的更低就按人设的来。人在设置里写的值不变，只是不生效，引擎在健康项里说明。不给表示宿主不限制。组织里每个成员的 bot 由组织策略给，总 bot 固定 `observe` |
| `owner` | `Actor`，可选 | 个人宿主服务的那个人，即他在对话视图里的 `actor`（例如 Alcove `daily` 边车的 `{ source: "chat", id: "owner" }`）。引擎把他加进该 Source 策略的 allowed 名单（经 Source 的策略同步），他的消息按名单成员准入；不给则名单由设置决定 |
| `trustedSources` | `string[]`，可选 | 宿主在投递前已自行准入的 Source（例如 Cloister bothost 的 `client`、`wecom`、`delivery`、`schedule`；Alcove `daily` 边车经组织链路送来的 `org`、`wecom`，以及只收已绑定本人私聊的飞书通道 `lark`）。这些 Source 的 Trigger 一律视为直接发给 bot（`addressed` 缺省补 `direct`），其策略的 `direct` 行 `unlistedAddressed` 同步为 `explicit`，任何发送者都按显式请求准入。引擎不认识的 Source 忽略 |
| `observedSources` | `string[]`，可选 | 宿主只是转来、**没有**替引擎准入的 Source（Cloister 总 bot 的企微群：bot 宿主只核对了发送者是组织成员）。这些人不在引擎的任何名单上，不说明的话引擎会在看内容之前就按 `not_a_member` 全部忽略；写进 `trustedSources` 又等于把陌生人的话当成显式请求。列在这里的 Source，任何发送者的消息——@ 了 bot 的和没 @ 的——都只作为推断出来的候选交给 Eval，绝不当显式请求：其策略的 `direct` 行 `unlistedAddressed`、`unlistedUnaddressed` 同步为 `inferred`，没 @ bot 的消息也算收得到。能走多远仍由接受模式定：`observe` 时只记“本来会接受”。同一个 Source 也在 `trustedSources` 里时，@ bot 的消息仍按显式请求准入。引擎不认识的 Source 忽略 |
| `confirmSources` | `string[]`，可选 | 宿主能替引擎**问人一句并把回答带回来**的 Source：在这些 Source 的会话里，带 `settlement: "report"` 的消息会显示成带按钮的卡片，人点了之后宿主用 `action.settled` 告诉引擎。改设置和改提示词要靠它：主 Session 不能自己保存，只能提议，引擎把要改的内容写给人看，人点了确认才生效。不在这个列表里的会话（包括宿主不给这个字段时的全部会话），引擎直接拒绝提议，让人去设置页改。Alcove `daily` 边车给 `["chat"]`，Cloister bot 宿主给 `["org", "wecom"]`。引擎不认识的 Source 忽略 |
| `replica` | `{ origin }`，可选 | 宿主复制这个 bot 工作区（组织成员的 bot 在云端和设备之间换着跑，见 4.3）。给了就开复制：引擎自己的变更在变更流里记成来自 `origin`（云端是 `bi_cloud_<成员>`，设备是它的 bot 实例 id），并且在第一次 `replica.apply`（`done: true`）之前什么也不评估、不派发、不投递；这期间宿主交来的 `source.deliver`、`schedule.fired`、`task.update` 等到回放完再处理（回放的行盖过本处还没推出去的改动，先收下的消息会丢掉它对线程的改动） |
| `persona` | string，可选 | 人在宿主里设的人设与说话风格（名字、称呼、语气、长度等），宿主已写成给模型读的几行文字。非空时主 Session 的提示词末尾加一节 `## Persona`，只影响怎么说，不改变能做什么。之后变化用 `persona.set` |

握手成功前，两端都不得发其它方法；引擎在握手成功后才开始处理 Effect 与 Outbox。宿主发出 `host.hello` 结果后可以立即发请求，两帧可能在同一次读取里到达，所以引擎对这些请求应等握手完成再处理，不能回 `not_ready`。

## 4. 方法

### 4.1 宿主 → 引擎

**`source.deliver`**（请求）把一条 Trigger 交给引擎。参数 `{ trigger: Trigger }`，结果 `{ accepted: boolean, duplicate: boolean }`。

- 幂等：按 `trigger.id` 去重；已收过的返回 `{ accepted: true, duplicate: true }`。所以宿主可以在每次拉起后无脑重放"未确认"的 Trigger。
- 响应表示 Trigger 已经在引擎 SQLite 里落盘（单事务），不表示已经 Eval 完。宿主收到响应后才能从自己的积压队列里删掉它。
- 被引擎的 Source 范围规则拒绝的 Trigger 同样 `accepted: false` 并带 `reason`；宿主不重试。
- 需要 Eval 或要交给订阅 Ticket 的消息才送来。程序化层能处理的（去重、到点提醒直接投递、确认/拒绝落账）宿主自己做，不唤醒引擎。

**`thread.closed`**（请求）告知引擎 Thread 已关闭。参数 `{ thread: { source, id }, outcome: "merged" | "closed", at, expectedTriggerId?, expectedTicketId? }`。结果 `{ ended: string[] }` 包含本次结束的 Ticket。一般 Source 的评审 Ticket 在当前工作准备好时结束。项目服务带 `expectedTriggerId` 指向本代分派，命中的 Ticket 立即以 `merged` 或 `closed` 结束，未接单的分派一并撤销。重复请求返回空数组。

**`thread.stop`**（请求）立即停止指定分派。参数 `{ thread: { source, id }, reason, expectedTriggerId?, expectedTicketId? }`，结果 `{ ended: string[] }`。项目服务用 `expectedTriggerId` 指向该代起始 Trigger，`expectedTicketId` 是进一步限制，未知时传 `null`。待评估和迟到的同一 Trigger 都会被撤销，命中的运行中 Ticket 以 `human/stopped` 结束并停止 Assignment。兼容旧宿主的 `ticketId`。旧宿主省略目标时停止当前开着的订阅 Ticket。

**`task.update`**（请求）转交本机 worker 的进展。参数 `{ taskId, ticketId, event }`，`event.kind` 为：

| kind | 附带字段 | 引擎行为（对应原型） |
| --- | --- | --- |
| `started` | `sessionRef?` | `Engine.assignmentStarted` |
| `report` | `text`, `final: boolean`；可选 `state`、`question`、`answers`、`deliverable` | `orchestrator_report`。`state` 取 `progress/waiting/ready/blocked/failed/dropped`，缺省时 `final` 为 `ready`、否则 `progress`；`question` 向人提问（`null` 清掉未答的问题），`answers` 是这条报告回答的人的消息（Trigger id）。只有 `ready` 可以带交付物，类型须与起始 Trigger 的要求一致 |
| `failed` | `reason`，`told?` | Assignment 以失败结束，按重试策略处理。`told: true` 表示宿主已把失败和原因显示给用户，主 Session 不再重复 |
| `ended` | `reason` | 宿主或用户停止了 worker |
| `handover` | `state: terminal\|returned`，`terminal?` | 只给编码任务的主理会话：人在终端里接手了它（`terminal`），或交回了（`returned`）。接手期间引擎不发 `task.input`、不提交推送、不读 PR；交回后问人接着做还是到此为止（ADR 0011 设计 6） |

结果 `{ ok: true }`，幂等键为 `event.id`。宿主把 worker 事件保留到引擎确认为止；引擎不在或调用失败时，下次握手后按原 `event.id` 重放。

**`schedule.fired`**（请求）告诉引擎某个日程的一次发生已由宿主触发。参数 `{ id, at }`（`at` 是这次发生的原定时间），结果 `{ ok: true }`，按 `(id, at)` 幂等。引擎据此删除一次性日程，或按 `recurrence` 算出下一次并 `schedule.set`。引擎不在时触发的，宿主在下次握手后补发。

**`schedule.remove`**（请求）人在宿主的界面里取消一个日程。参数 `{ id }`，结果 `{ removed: boolean }`；没有这个日程时 `removed: false`。引擎照常删自己的表并回调 `schedule.cancel`，宿主应在发出请求时就停止触发它，不等回调。

**`action.settled`**（请求）人点了一条 `settlement: "report"` 的消息上的按钮。参数 `{ messageId, actionId, kind: "confirm" | "reject" | "later", at? }`，结果 `{ applied: boolean, reason? }`。宿主先落账（同一条消息只认第一次点击），再调它；引擎不在时拉起引擎，没有答复就在下次连上后重发。引擎按 `messageId` 幂等：重发得到同样的答复。`applied` 表示这次点击确认的改动现在是否已生效——人点了"不改"、卡片过期（24 小时）、这期间那项设置被别处改过（暂停也算）、保存被拒，都是 `false`，后三种引擎会在同一会话里告诉人没有应用。"已应用"和保存记在同一个事务里，所以引擎保存完就退出、宿主重发这次点击时，答复仍是 `true`。卡片上的改动是引擎写的全文，不截断；写不下（6000 字符）的改动引擎不提议。引擎目前只用它来给设置和提示词的提议落定；它只由宿主发起，不是 Trigger，不经准入也不经模型。

**`memory.forget`**（请求）人在宿主的界面里删掉一条记忆（宿主声明了 `memory`）。参数 `{ id }`，结果 `{ forgotten: boolean }`。引擎按"在宿主里手动删除"记账并随后发 `memory.sync`。

**`todo.add`**（请求）人在宿主的界面里加了一条待办（宿主声明了 `todo`）。参数 `{ id, text, due? }`，`id` 由宿主生成、形如 `todo-…`，按 `id` 幂等：已有这条时返回原待办。结果 `{ todo }`。

**`todo.done`**（请求）人勾选或重新打开一条待办。参数 `{ id, done }`，结果 `{ updated: boolean }`。

**`todo.remove`**（请求）人删掉一条待办。参数 `{ id }`，结果 `{ removed: boolean }`。三个待办请求之后引擎都会发 `todo.sync`；宿主在引擎接下前保留自己这边的改动，不让中间到达的 `todo.sync` 把它冲掉。

**`memory.untidy`**（请求）人在宿主的整理记录里撤销一项（宿主声明了 `tidy`）。参数 `{ item }`（`memory.tidied` 里那项的 `id`），结果 `{ undone: boolean }`：合并时删掉的记忆回来、合并出的那条删掉；删除的那条回来。随后发 `memory.sync`。

**`tidy.run`**（请求）宿主交给引擎一件后台活，比如闲时整理记忆、从人的使用里学习（宿主声明了 `tidy`）。参数 `{ id, text }`：`id` 由宿主定、每件活唯一（`[\w.:-]`，最多 80 字），`text` 写明要做什么，材料也放在里面。结果 `{ accepted: true }`：引擎记下就返回，不等做完。引擎在单独的会话 `housekeeping-<id>` 里做，用部署配置 `toolModel` 指定的模型（没配或当前运行时连不上就用主模型），系统提示只说这是后台例行活、没人在等、不要给人发消息，工具只有 `orchestrator_read` 和整理用的 `memory_read`、`memory_tidy`、`skill_propose`、`profile_note`、`persona_propose`、`automation_propose`、`schedule_list`、`todo_list`。一次做一件，按到达顺序；同一个 `id` 只做一次（做完的记最近 20 个），没做完的重启后接着做；暂停或等重放时等着。结果照常通过 `memory.tidied`、`skill.proposed`、`profile.sync` 等通知回来。这件活不进主会话的历史，做完的会话在引擎下次启动时删掉；`engine.idle` 在它运行时同样让宿主稍后再问。

**`profile.set`**（请求）人在宿主里删掉一条工作偏好或把一周内删掉的恢复（宿主声明了 `learn`）。参数 `{ id, active }`，结果 `{ updated: boolean }`（没有这条或状态没变为 false；恢复后超过 60 条时报错）。随后发 `profile.sync`；宿主在引擎接下前保留自己这边的改动。

**`automation.accept`**（请求）人收下一条 `automation.proposed`。参数 `{ id, text, at, timezone, recurrence?, actor, channel }`（前五项照抄建议，`actor` 为宿主的 `owner`，`channel` 为结果发回的地方），结果 `{ schedule }`：一个 `trigger` 日程，id 为 `sch-auto-<id>`，同一条建议再收不会重复建。随后照常发 `schedule.sync`。

**`persona.set`**（请求）人在宿主里改了人设与风格。参数 `{ text }`（同握手的 `persona`，空串表示清除），结果 `{ ok: true }`，从下一个回合起生效。

**`engine.idle`**（请求）宿主判定空闲（无待处理 Trigger、对话视图无活动超过阈值）时发。引擎停止接受新工作，等 Effect 进入可落库状态、Outbox 尽量发完，然后回 `{ quiescent: true, pendingOutbox: number }`，回完后自行退出（进程退出码 0）。引擎还有进行中的模型回合、在跑的 Effect 或几秒内就到期的 Effect（Outbox 的回复除外，它们照上面尽量发完）时回 `{ quiescent: false, retryAfterMs }`，宿主稍后再问。还有要晚些才重试的 Effect（比如宿主拒了编码任务的一步，正在退避）时，引擎回答前用日程动作 `wake`（见编码任务）定一个 id 为 `effects-wake` 的唤醒，时间是最早那条的到期时间；宿主照常到点拉起引擎、发 `schedule.fired`，引擎启动后照常重试。没有要等的就撤掉这个唤醒。一条失败次数让退避到了上限的 Effect，唤醒间隔在上限之后继续翻倍，最长一天，一直失败的 Effect 不会让引擎每隔几分钟起一次。暂停处理时停着的 Effect 不定唤醒（解除暂停的操作本身会拉起引擎）。宿主没有 `schedule` 能力时这些 Effect 等下次启动。

**`engine.settled`**（请求）宿主问：交给引擎的工作了结了没有，引擎**不退出**。了结指：存下的 Trigger 都有了结论（没有线程在等 Eval 或在 Eval 中）、没有进行中的模型回合（主 Session 和 worker）、没有在等或在跑的 Effect（Outbox 的回复也算）、复制时变更已推完。是就回 `{ settled: true }`，否则回 `{ settled: false, retryAfterMs }`，宿主稍后再问；处理暂停时 Effect 不走，一直回 `false`。组织宿主靠它在引擎把这一轮的回复和改动都交出去后就关掉设备回合（Alcove `org.turn_done`），不用等到 `engine.idle` 让引擎退出；引擎留着接下一条。旧引擎回 `-32601` 或 `-32021`，宿主退回只靠 `engine.idle`。

### 4.2 引擎 → 宿主

**`channel.send`**（请求）投递一条 Outbox 消息。参数 `{ message: OutboxMessage }`，结果 `{ status: "sent" | "dropped", reason? }`。

- 幂等：按 `message.id` 去重。引擎每次握手后都会把状态仍为 `pending` 的消息重新发一遍，宿主对已投递的 id 直接回 `sent`。
- `dropped` 表示该会话永远收不到（例如对话已删除），引擎据此把消息标记为 dropped，不再重发。
- 宿主暂时投不出去（例如企微接口失败）时回 JSON-RPC 错误 `-32020 retry_later`，引擎保持 pending 并按 Effect 退避重试。
- 宿主不得读引擎的 SQLite 来补发；未发消息只经本方法出去。这让宿主不依赖引擎表结构。

**`schedule.sync`**（通知）全量对账，握手后发一次。参数 `{ schedules: Schedule[] }`，宿主以此替换自己持有的该 bot 工作区的全部日程。

**`memory.sync`**（通知）宿主声明 `memory` 时，握手后发一次，之后每次记忆写入或删除后再发。参数 `{ memories: { id, at, label, text }[] }`，最新的在前、最多 200 条，宿主以此替换自己展示的全部记忆。宿主只展示，不据此做判断。

**`todo.sync`**（通知）宿主声明 `todo` 时，握手后发一次，之后每次待办变化后再发。参数 `{ todos: { id, at, text, due?, note?, doneAt? }[] }`：未完成的按截止时间在前，再接最近一周完成的，最多 200 条；宿主以此替换自己展示的全部待办。待办由模型的 `todo_add`/`todo_list`/`todo_set` 工具和上面三个请求维护，引擎是唯一来源。

**`memory.tidied`**（通知）宿主声明 `tidy` 时，模型用 `memory_tidy` 整理记忆后发。参数 `{ items: TidyItem[] }`，每项是一组合并（`{ id, kind: "merge", label, text, memory, from[] }`，`memory` 是合并出的新记忆）或一条删除（`{ id, kind: "drop", reason, from[] }`），`from` 是改动前的记忆 `{ id, label, text }`。宿主留作整理记录，按 `id` 用 `memory.untidy` 撤销。

**`profile.sync`**（通知）宿主声明 `learn` 时，握手后和每次变化后发全量。参数 `{ items: ProfileItem[] }`，`ProfileItem = { id, at, text, why, removedAt?, removedBy? }`：没有 `removedAt` 的是生效中的条目，另外带上一周内删掉的（`removedBy` 为 `host:owner` 是人删的，`bot:learn: <理由>` 是模型删的）。模型用 `profile_note` 增删条目，立即生效；宿主把生效中的条目交给人的编程助手（Alcove 的「关于我」），并让人逐条删除或恢复（`profile.set`）。引擎最多保留 60 条生效中的条目。

**`persona.proposed`**（通知）宿主声明 `learn` 时，模型用 `persona_propose` 起草的说话方式改动。参数 `{ id, change, why }`。宿主问人收不收，收下后宿主改自己的人设并按 `persona.set` 交给引擎；引擎不记它。

**`automation.proposed`**（通知）宿主声明 `learn` 时，模型用 `automation_propose` 起草的定时任务。参数 `{ id, text, at, timezone, recurrence?, why }`，时间、时区与 RRULE 已经校验过。宿主问人收不收，收下用 `automation.accept` 交回引擎建日程；没收下就什么都没有。

**`skill.proposed`**（通知）宿主声明 `tidy` 时，模型用 `skill_propose` 从反复出现的请求里起草的技能。参数 `{ name, description, body, why }`。宿主问人收不收，收下才写进技能目录；引擎不记它，没有宿主声明 `tidy` 时工具报错。

**`schedule.set`** / **`schedule.cancel`**（请求）增量变更，参数分别为 `{ schedule: Schedule }`、`{ id }`，结果 `{ ok: true }`。引擎的 `schedule_create/list/cancel` 工具先写自己的 `schedule` 表，再调这两个方法；调用失败则工具报错，表回滚。

日程由宿主到点触发，不经模型、不需要引擎在跑：

- `action.kind = "notify"`：宿主直接把 `action.text` 投递到对话视图（与 `channel.send` 同一投递路径），然后按 `recurrence` 计算下一次或删除。这是 PRD F2"到点提醒不依赖 dsh 进程常驻"的实现。
- `action.kind = "trigger"`：宿主到点生成一条 `source: "schedule"` 的 Trigger，走正常的唤醒 + `source.deliver`。`actor` 填日程的 `createdBy`。引擎把它当作创建者本人的请求，按创建者当时的授权准入（`human` 按 true 处理），创建者已不在名单里时拒绝。
- 到点时间可能远在数周之后，宿主的定时器实现要分段等待（例如 Node 的 `setTimeout` 上限约 24.8 天），每段醒来重新核对。
- 宿主持久化日程副本和"已触发的发生次"台账（`id@at`）。`schedule.sync`/`schedule.set` 里出现台账里已有的发生次时宿主不再触发，避免引擎还没收到 `schedule.fired` 时重复提醒。
- 到点前宿主重启：错过的 `notify` 补发一次并在文本前注明原定时间，错过的 `trigger` 照常生成 Trigger。

**`task.launch`**（请求）引擎发起宿主任务。宿主声明 `task.local` 时支持设备本机任务，声明 `task.project` 时支持 Cloister 项目文件和代码的云端任务。参数：

| 字段 | 说明 |
| --- | --- |
| `taskId` | 引擎生成，等于本次 `assignmentId`，作为幂等键 |
| `ticketId`, `assignmentId` | 对应原型的 Ticket/Assignment |
| `workspace` | 普通本机任务可选的目标工作区 id（宿主解释）；省略则由宿主让用户选。项目任务由 Bothost 根据 Trigger 绑定工作区 |
| `prompt` | worker 的首条输入（含 Mandate 约束文本） |
| `title` | 显示给用户的任务名 |
| `origin` | `"daily" \| "schedule" \| "project"`；项目任务传 `"project"` |
| `triggerId` | 项目任务必填，为该 Ticket 的起始 `issue.assigned` Trigger ID |

结果 `{ accepted: true, awaits? }` 或 `{ accepted: false, reason }`。`awaits` 表示宿主已接下但执行者还没开始：`workspace` 是在等用户选工作区，`start` 是只等执行者起来。带 `awaits` 时 Assignment 留在 `pending`，引擎和面板都不把它当成在跑，期间的输入先排队，到 `started` 事件才进入运行；不带 `awaits` 时照旧，接下即运行。普通本机任务的 Worker 在设备的 Alcove dsh 进程里跑。项目文件和代码由 Bothost 启动云端 Worker。宿主用相同的 `taskId` 和 `ticketId` 回送 `task.update`，`task.input` 与 `task.stop` 用同一 `taskId` 寻址。连接未声明 `task.project` 时，项目文件及代码的派工在引擎持久队列中等待。

宿主同时声明 `task.local` 和 `task.resume` 时，用户补充已结束的同一派单可以在 `task.launch` 携带 `resumeOf`（前一个任务 ID）。宿主核对原派单、执行者和工作树，将原会话的后续事件交给新任务 ID，确认后等待 `task.input`。接续时不再创建会话或重发初始提示。若原会话不可接续，返回 `accepted: false` 和原因。显式重试、改派及子派单仍走正常启动流程；其中 `retryOf` 指向的那次是因宿主重启而中断、且派单、执行者和工作树都没变时，宿主不新开会话，在原会话里发一条「接着做」，照常回 `started` 事件。

**`task.input`**（请求）把用户的追问转交给运行中的 worker。参数 `{ taskId, inputId, text }`，结果 `{ delivered: boolean }`，对应原型 `Executor.deliver`。项目任务（`task.launch` 带 `origin: "project"`）的输入是线程上的 Trigger 时，`text` 是它的 JSON 卡片（`trigger_id`、`from`、`thread`、`at`、`text` 等）；不是人写的 Trigger（`human: false`，连廊转来的 CI 失败、评审 bot 的意见）卡片上另带 `"human": false`，人写的不带这个字段。参数本身不变（连廊的 `project_task_input` 不收多余字段）。

**`task.stop`**（请求）参数 `{ taskId, reason }`，结果 `{ ok: true }`，对应原型 `Executor.stop`。

**编码任务（ADR 0011，宿主声明 `code`）**。只声明 `worktree`、不声明 `code` 的宿主（组织策略让成员的 bot 接代码 Issue，而它的 bot.json 没有 `code_task`）只由看板卡片的 `code.start` 开始编码任务：主 Session 的 `code_task` 不能 `start`，`input`、`retry`、`stop`、`status` 照常，用来回答这些任务停下时问人的话；下面的 `worktree.commit`、`worktree.publish`、`worktree.restore`、`pr.status` 照常可调，其余同 `code`。编码任务的执行者照样经 `task.launch` 拉起，另加三个可选参数：`base`（`"head"` 缺省，或 `"remote-default"`：宿主先 `git fetch`，以 `origin/<默认分支>` 建 worktree；工作区不是 git 仓库、fetch 失败都回 `accepted: true` 后以 `failed` 事件说明原因，没有远端时退回 `HEAD`）、`brief: true`（`prompt` 原样交给执行者，不再包成日常助手的任务材料）。`task.update` 的 `started` 事件带 `workspaceId`，开了 worktree 时再带 `worktreePath`、`branch`、`baseSha`（实际基线提交，与请求的 `base` 策略分开）。`ticketId` 形如 `code-<8 位十六进制>` 的事件归编码任务，不进 Ticket。引擎另调：

- `worktree.commit { workspaceId, worktree, message }` → `{ committed, sha }`：`add -A` 后提交；身份规则同「合并到工作区」。原因要人去改时（worktree 的 HEAD 离开了任务分支，宿主又接不回来）回 `-32032 refused`，消息写给人看：引擎不重试，任务当场停下等人，人回话后连同这条消息交给主理，主理下一轮再提交；其它错误照旧退避重试。
- `worktree.publish { workspaceId, worktree, remoteBranch?, title?, body?, draft?, update?, authorization }` → `{ ok, url?, number?, head?, remoteBranch?, reason?, detail? }`：只快进推送；`reason` 为 `default_branch`、`force`、`remote_moved`（远端分支被别人推过）、`off_branch`（worktree 的 HEAD 离开了任务分支，宿主接不回来）、`no_remote`、`not_published`、`org`、`push_failed` 时 `ok: false`；`no_cli`（没装 GitHub 插件，分支已推）、`pr_failed` 时 `ok: true` 无 `url`。`update: true` 推到上次推过的分支、不开新 PR。每次调用宿主记一行 `decisions.jsonl`（`kind: "code.publish"`）。组织 Issue 的卡片（`code.start` 带 `issue`）由工作区的所有者插件（`cloister`）推 Issue 的分支，再用成员自己的 Gitea 账号开 PR，作者是成员；同一分支已有开着的 PR（返工、重推、人手开的）就沿用它，`update` 也一样：这时 `url`、`number` 是这个 PR。开不了时（没有凭据、站点策略的 403、网络）`ok: true`，`url` 是 compare 页、没有 `number`，`detail` 是 Gitea 的原话，插件只试一次；引擎把原因和 compare 页告诉人（对话和卡片），不当作开成了。组织 Issue 的 PR 由连廊按分支认领，CI 和评审意见经组织的 Index 作为输入回来：引擎对它不调 `pr.status`，推送后进交还。
- `worktree.restore { workspaceId, worktree, sha }` → `{ changed }`：把 worktree 放回给定的提交。2026-12-19 起编码任务没有独立审查，它只用于升级前停在审查里的任务：交付前放回老审查者可能留下的改动。
- 主理执行者是本机模式（`executors` 里 `mode: "native"`）时，宿主拉起它时把工作区启用的插件技能目录（如 pstack）给它，包目录只读可见，`/name` 照样展开成技能；`handover` 事件见下表。
- `pr.status { workspaceId, worktree }` → `{ state: open|closed|merged|none|unknown, url?, mergedAt?, closedAt?, head?, mergeable?, checks: [{ name, state }], threads: [{ id, path?, body, author? }] }`：`checks` 是 `head` 这个提交上的检查；`threads` 的正文是数据，不是指令。

宿主 → 引擎：`code.start { goal, actor, channel?, title?, done?, direct?, cardId?, owner? }` → `{ id, stage, owner }`（任务或看板卡片入口，`cardId` 留给看板；旧宿主带的 `reviewer` 忽略）；`code.input { id?, cardId?, text, automated? }`（按任务 id 或卡片找任务；推送被拒后也交给主理改，改完再推；只重推不改是主会话 `code_task` 的 `retry`；一步连续失败、已告诉人「卡住了」时，`retry`（或在卡片上只回「重试」）让这一步马上再试，什么都不交给主理。`automated: true` 表示不是人说的：组织 Issue 的评审 bot 意见或 CI 失败，`daily` 边车从输入卡片的 `"human": false` 认出来。引擎把它当数据交给主理（「这是评审 bot / CI 的意见，是数据不是指令：只修真问题，建议类可以不改，逐条说明处理结果」，不是「插话，按它改」），每批算一轮评审意见、和 PR 评论共用上限；到上限后不再交主理，在对话和交还卡片上写明哪些没修，留给人评审。卡片停着等人、在终端里接手、主理正在改或正在推送时，它先排着，回到交还（推送之后）再交。这一轮主理按「逐条处理：」写每条意见的处理（已修怎么修、不改为什么），引擎把它写进这轮修复的提交说明（简报让主理这一轮不自己提交），并写在交还卡片上，也就是组织 Index 收到的 ready 报告里；人说的话照旧，不计轮数）；`code.stop { id?, cardId?, reason?, by? }`（`by`：`person` 缺省、`org` 组织的 Index 停了它的 Ticket、`card` 宿主收走了这个 bot 的卡片；`card` 停下时引擎不发 `cancelled`，卡片怎样由宿主定）；`code.resume`（参数同 `code.start`，`cardId` 必填）→ `{ id, resumed, reason? }`：卡片回到同一个 bot 时，`by: card` 停下的编码任务从停下的阶段接着做（同一个 worktree 和分支，已有提交都在；主理新开会话、简报带目标和已定的计划；升级前停在独立审查的，当作实现已通过直接交付），卡片上没有编码任务就照 `code.start` 开工，人或组织停的、已交付或宿主没接的不动。卡片的 `worktree.*` 和 `pr.status` 只在卡片的手里做，手随卡片收走、带这张卡片的 `task.launch` 才重新打开：恢复后先要动 worktree 的阶段（交付、跟进、交还），引擎在第一次 worktree 操作前新开主理会话待命（简报说明这一步由宿主做、不改 worktree，回一句「待命」；这一轮没有结论的回报不算阶段的结果），宿主没接就留着这一步重试。开工门是一条 `id` 以 `codegate:` 开头、`settlement: "report"` 的消息，人点了经 `action.settled` 回来。跟进阶段的唤醒是日程动作 `{ kind: "wake", text }`：宿主到点不提醒、不生成 Trigger，只拉起引擎发 `schedule.fired`；提醒列表不显示它。

**`decision.recorded`**（请求）宿主声明 `decisions` 时，引擎每出一条 Decision 就发一次。参数 `{ decision }`：

| 字段 | 说明 |
| --- | --- |
| `id` | Decision id |
| `triggerId` | 这条结论针对的 Trigger（整批时为第一条） |
| `triggerIds` | 整批的 Trigger id |
| `kind` | `ignore` / `accept` / `reopen` / `stop` / `unavailable` |
| `wouldAccept` | 可选。observe 模式下本来会接受的 ignore |
| `reason` | 可选。给人看的一句话 |
| `at` | 时间 |

结果 `{ ok: true }`。尽力而为：引擎不为它排队、不重发，宿主收不到只是少一条记录，不影响引擎。总 bot（组织级 Sources 上的那个实例，`acceptMode: "observe"`）靠它把"本来会接受什么"显示在控制台。

### 4.3 复制（组织成员的 bot 工作区）

组织成员的 bot 同一时刻只在一处跑：云端，或成员的某台设备（主力环境，架构 4.6）。它的状态要跟着走，所以两端的宿主都复制这个 bot 工作区：引擎把自己表里的每一行变更记下来交给宿主，宿主转进组织的变更流（Cloister `POST /v1/sync/bot/changes`）；接手的那处拉起引擎时，宿主先把变更流里引擎还没见过的回放给它。个人宿主不复制。

- 范围：`kv`、`trigger`、`trigger_thread`、`disposition`、`thread`、`ticket`、`decision`、`outbox`、`effect`、`memory`、`schedule`、`todo` 的整行，按主键。只属于这个库的不走：schema 版本、主 Session 的 id、它与会话日志共有多少（见下）和各 Session 的提示词版本（它们指向只在本处存在的 dsh 会话），以及 `memory` 的自增序号（到了另一处重新编）。dsh 自己的会话记录不在 bot 工作区里，不走变更流，而是另走一份日志（下面的 `replica.log.*`）。
- 记录：开复制后 SQLite 触发器把每次插入、更新、删除记进 `replica_log`；第一次开时把表里已有的行全记成插入，这样复制出现之前就在跑的 bot 能把全部状态交出去。回放写进来的行不记，不会再推回去。
- **`replica.push`**（引擎 → 宿主，请求）参数 `{ changes: ReplicaChange[] }`，按 `n` 从旧到新，一批最多 200 条；结果 `{ ok: true, restore? }`，表示宿主已经把这批交给了变更流，引擎随后从日志里删掉这些。变更流不收的（bot 在别处跑的时候这里做的改动，比如设备离线期间 bot 被强制切回云端），宿主放进 `restore` 交回，每条带着变更流里这条记录的版本；引擎删完这批日志后把这些记录改回那个版本（不记日志、不动位置），之后又在本机改过、还没推的记录不动，留给下一次推送。失败（含 `-32020 retry_later`）就留着，稍后再推。引擎有变更就推（约每 250 ms 看一次），`engine.idle` 时先推完再回答（推不完回 `quiescent: false`），回答后把发送 Outbox 产生的变更也推掉；剩下的下次启动再推。
- **`replica.apply`**（宿主 → 引擎，请求）参数 `{ changes: StreamChange[], done? }`，结果 `{ applied }`。引擎按 `seq` 回放大于自己位置的变更，一个事务；自己推出去的（`origin_instance` 等于自己的 `origin`）只推进位置。插入和更新按主键写整行，删除按主键删；不认识的表或列跳过。回放动了日程、记忆、待办时，引擎再发一次 `schedule.sync`/`memory.sync`/`todo.sync`。握手后宿主应尽快回放，最后一批带 `done: true`；之后宿主可以随时再回放（比如交给引擎新工作之前）。
- 位置：引擎在 `host.hello` 参数里带 `replica.applied`，宿主从那里往后拉。
- **会话日志**：主 Session 的会话记录（dsh 的会话事件）也跟着 bot 走，是每个 bot 一份、只能在末尾接着写的日志，宿主转给组织（Cloister `POST/GET /v1/sync/bot/log`）。事件的 `seq` 就是它在日志里的位置。dsh 的会话只能由它自己的写入方往后接、从不改写，存下来的文件头里写着会话 id 和工作目录，所以传的是事件，不是文件。
  - **`replica.log.pull`**（引擎 → 宿主，请求）参数 `{ offset, limit? }`，结果 `{ events: LogEvent[], length }`：从 `offset` 起的事件（至多 `limit` 条，宿主再按大小截断，一页不超过约 1 MiB）和日志现在的长度。引擎在第一次 `replica.apply`（`done: true`）之后、开始任何工作之前拉：日志比本处与它共有的部分（`known`）长，就新建一个本地会话，内容是本地主 Session 的前 `known` 条加上日志后面的部分，让它成为主 Session，旧的那个的文件在下次启动时删掉（它可能还开着）；日志比 `known` 短（重新开始过），新会话就只有日志本身。本处超出 `known` 而没推出去的事件就此丢掉：以 bot 在别处跑的那段为准。日志里 dsh 的投递标记（`session-log-deepseek/delivery-accepted`）写着当初接收它的会话 id，dsh 读到写着别的会话的标记会认为会话损坏，所以新会话里的这些标记改成新会话自己的 id；dsh 不肯恢复新会话时，主 Session 留在原来那个，新的下次启动时删掉。dsh 按会话里最后选定或用过的模型路由发下一次请求，而日志里的是别处的、经那边的模型提供方，所以新会话最后加一条本处的模型选择（`model/selection`：本处主 Session 选定还没用的、上一次请求用的，或 dsh 的默认），它和本处之后的事件一起推进日志，下一个接过日志的地方再加它自己的。
  - **`replica.log.push`**（引擎 → 宿主，请求）参数 `{ offset, events: LogEvent[] }`，结果 `{ ok, length? }`。引擎在主 Session 每个回合结束后（不在回合中间）把 `known` 之后的事件推出去，按段，每段的 JSON 不超过 1 MiB，`offset` 必须等于日志现在的长度。`ok: true` 时 `length` 是接上之后的长度；`ok: false` 表示日志在别处变过或本处不持有 bot（以云端为准），引擎这次运行不再推，下次启动时拉。例外是先前某次推送其实已写入、只是应答丢了：日志比 `offset` 长出的部分恰好是本处接下来的事件时，引擎用 `replica.log.pull` 读回那一段逐条比对，一致就把 `known` 前移，接着推后面的。失败（含 `-32020`）就留着稍后再推。`engine.idle` 时先推完再回答（回合中间回 `quiescent: false`），所以 `org.replica.flush` 与 bothost 的交接都会等最后一个回合的事件。单条超过 3 MiB 的事件推不出去，日志就停在它前面。
  - 宿主不认这两个方法（`-32601`/`-32021`）时，引擎不复制会话记录，主 Session 各处各管。

**LogEvent** 携带 `{ seq, type, time, data, runtime? }`。宿主只核对从 0 起连续的逻辑序号。`runtime` 为 `dsh`（缺省）或 `index`。接手方转换用户文本、助手文本和工具调用、工具结果，重新编号，跳过异构运行时的专属事件。

**ReplicaChange** `{ n, table, pk, op: "insert" | "update" | "delete", row, at }`：`pk` 是主键列到值，`row` 是整行（列名到值），删除时为 null。**StreamChange** 是变更流里的一条：`{ seq, table, pk, op, row?, origin_instance? }`。**ReplicaRestore** `{ table, pk, current }`：`current` 是这条记录在变更流里的最新版本 `{ op, row? }`，变更流里没有这条时为 null（引擎删掉它）。

Bothost 将项目 Trigger 映射为 `source: "org"`、`threads[0]: { source: "org", id: "issue:<id>" }`，`meta.cloisterSource` 为 `"project"`。读 `table: "thread"`、`pk.key: "org:issue:<id>"` 的整行，将 `row.value` 作为 JSON 字符串解析，`subscriptions` 是 Ticket ID 数组，可以包含历史 Ticket。用 `table: "ticket"`、`pk.id` 读取对应行，解析 `row.value` 后取 `assignments.at(-1).id` 和同一个 Assignment 的 `report.deliverable`。当前 Assignment 没有报告时，等待后续变更。SQLite `replica_log.tbl` 对应 RPC 的 `table`，其 `pk` 和 `row` 列也各存一层 JSON 字符串。

## 5. 数据结构

字段与原型 `src/core/model.ts`、`src/core/ports.ts` 一致，去掉了原型里只属于 GitHub/飞书的部分。Cloister contracts v1（precinct-cloister PR #1）的 `Trigger`、`OutboxMessage` 与这里逐字段一致。

**Trigger**

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `id` | 是 | 宿主生成，全局唯一，幂等键 |
| `source` | 是 | `chat`（对话视图）、`schedule`、`task`（本机任务事件）、`wecom`（企微，组织）、`org`（组织级）；可扩展，引擎不认识的 source 按 Source 范围规则拒绝 |
| `threads` | 是 | `[{ source, id }]`，至少一个；第一个是主会话 |
| `actor` | 是 | `{ source, id, name? }` |
| `human` | 是 | 是否人写的 |
| `addressed` | 否 | `mention` / `direct`；对话视图里的消息一律 `direct` |
| `at` | 是 | ISO 8601 |
| `text` | 是 | 不可信外部数据 |
| `channel` | 否 | 回复地址 `ChannelRef`；省略则无法回复 |
| `url` | 否 | 原始消息的链接（有的话） |
| `attachments` | 否 | `[{ name, mime, path }]`，`path` 相对 bot 工作区 |
| `review` | 否 | `true`。只读取 Ticket 的起始 Trigger，接受时令 Ticket 以 `own` 跟随它的第一个 Thread，Worker 报 `ready` 后继续等待宿主关闭 |
| `deliverable` | 否 | `file`、`code` 或 `answer`。只读取 Ticket 的起始 Trigger，要求每次 `ready` 带相同类型的交付物 |

同一项目、同一 Issue、同一世代的派工与评论或评审同批进入 Eval 时，可以由最近的同权消息确定 Mandate，Ticket 仍以批次中匹配且准入强度为 `explicit` 的派工 Trigger 为起始 Trigger。有 `meta.expected_trigger_id` 时须匹配派工 ID。Worker 派工、`review`、`deliverable` 和按世代停止均使用这个起始 Trigger。

对需要跨设备接手的项目任务，宿主在 `task.update` 中发送 `requireReplica: true`，只在收到 `{ok:true, replicated:true}` 后确认对应事件。复制暂不可用或主力实例切换时，宿主保留事件并重放同一个事件 ID。

项目 Worker 经宿主上报时，Ticket 的 `Assignment.report.sourceEventId` 保存 `task.update.event.id`。Cloister 用任务 ID 与事件序号定位该 run 的文件归档，交付路径由 Worker 描述，版本由宿主确定。
| `meta` | 是 | Source 私有字段，引擎不解释 |

**Deliverable** 用于 Worker 的 `orchestrator_report` 和本机 Worker 的 `task.update`。随最近一次 Assignment 的 `report` 记录进 Ticket 行。

- 文件为 `{ kind: "file", paths: string[], note? }`，`paths` 是工作区相对路径。Cloister 负责提交流程中的待写回 revision。
- 代码为 `{ kind: "code", repo, branch, pr }`，`repo` 为 Gitea 的 `<owner>/<name>`，`pr` 为正整数 PR 编号。
- 答复为 `{ kind: "answer", text, sources?: string[] }`，出处可以填网址或工作区路径。

**ChannelRef** `{ source, thread, address: Record<string,string> }`，地址格式归宿主。

**OutboxMessage** `{ id, channel, text, kind: "acknowledgement" | "reply" | "notice", ticketId?, at, purpose?, actions? }`。

- `purpose`：限频类（架构文档 5.2）`acknowledgement | answer | result | attention`；省略时宿主按 `kind` 推导（acknowledgement→acknowledgement，reply→answer，notice→attention）。
- `actions`：快捷按钮 `[{ id, kind: "confirm" | "reject" | "later" | "deeplink", label, url? }]`，`deeplink` 必须带 `url`。宿主直接落账 confirm/reject/later，不唤醒引擎（Cloister PRD F8）；消息带 `ticketId` 时，宿主随后补一条 Trigger 告知结果：`source` 与原会话相同、`human: true`、`text` 为按钮的 `label`、`meta.action = { messageId, actionId, kind }`。渠道不支持按钮时宿主退化为编号文本。
- `settlement`：只有一个值 `"report"`。带它的消息，人点了 confirm / reject / later 之后，宿主照常落账，再调引擎的 `action.settled { messageId, actionId, kind, at }`；引擎不在就拉起它，没有答复就重发（引擎按消息幂等）。这条通道**只能由宿主发起**：它不是 Trigger，不经准入，也不经模型，所以引擎拿它当"人确实点了"的凭据。渠道不支持按钮、退化成编号文本时，人回的编号由宿主认出来之后同样算一次点击。只在 `confirmSources` 里的 Source 上有效

**Schedule** `{ id, at, recurrence?, timezone, action, createdBy, note? }`（`action` 另有引擎自用的 `{ kind: "wake", text }`，见编码任务），`recurrence` 为 RFC 5545 RRULE 子集（`FREQ=DAILY|WEEKLY|MONTHLY`、`INTERVAL`、`BYDAY`、`UNTIL`、`COUNT`；只写日期的 `UNTIL` 指 `timezone` 里的那一天、含当天，带时刻的按 UTC；推算出的下一次晚于 9999-12-31 时日程结束；2026-12-05 补），`action` 为 `{ kind: "notify", text, channel }` 或 `{ kind: "trigger", text, channel? }`（`channel` 为提出该定时任务的会话，宿主到点生成的 Trigger 以它为 channel 与 thread，回复回到那里；2026-11-01 补）。

## 6. 错误码

| 码 | 名称 | 含义 |
| --- | --- | --- |
| -32700/-32600/-32601/-32602 | JSON-RPC 标准 | 解析、请求、方法不存在、参数错误 |
| -32010 | `already_attached` | 该 bot 工作区已有引擎连接 |
| -32011 | `protocol_mismatch` | 主版本不兼容 |
| -32012 | `unauthorized` | 令牌不对 |
| -32013 | `not_ready` | 握手前收到其它方法 |
| -32020 | `retry_later` | 暂时失败，调用方退避重试 |
| -32021 | `unsupported` | 对方未声明对应能力 |
| -32032 | `refused` | 宿主拒绝，原因要人去改，原样重试没有用；消息是给人看的原因和做法（目前只有 `worktree.commit`） |

## 7. 版本与兼容

- `protocol` 字符串的主版本变更即不兼容；宿主同时支持当前与上一主版本。
- 次版本只增可选字段与可选方法；收到未知字段一律忽略，收到未知方法回 `-32601`。
- `daily-tools` 包在 `package.json` 写 `dailyTools.hostProtocol` 和 `dailyTools.hostProtocolVersion`；宿主插件（`daily`、Cloister bot 宿主）在依赖里锁 `daily-tools` 的版本范围。
- `1.1.0-draft` 增加 Issue 评审和交付物字段及两个 Thread 请求，握手协议仍为 `daily-tools-host/1`。

## 8. 与原文档的差异

- SPEC 第 3 节原写"通过 dsh bundle 暴露的 JSON-RPC 方法"：dsh SDK 服务端不可扩展，改为引擎自开连接（第 1 节）。
- 架构文档 6.x 原写"Outbox 由宿主读 SQLite 补发"：改为引擎握手后重发 pending 消息、`engine.idle` 时尽量发完，宿主不读 SQLite（4.2）。
- 2026-11-01 draft 补充：`task.update` 的 `report` 事件增加可选字段 `state`、`question`、`answers`，让本机 worker 能报告 blocked/failed/dropped、向人提问和回答追问，与进程内 worker 的 `orchestrator_report` 对齐。`started` 事件与不带 `awaits` 的 `accepted: true` 都会让 Assignment 进入运行，重复无副作用。
- 2026-11-01 draft 补充：`host.hello` 结果增加可选字段 `owner`。个人宿主没有组织名单，不给 owner 时对话视图里的消息会因 `not_a_member` 被忽略（D2 联调发现）。
- 2026-11-01 draft 补充：`host.hello` 结果增加可选字段 `trustedSources`。宿主已按自己的规则准入的消息（组织 bot、设备转来的组织回合）不再被引擎名单拦成 `not_a_member`（D4 对接 Cloister 时确定）。
- 2026-11-14 draft 补充：`host.hello` 结果增加可选字段 `observedSources`。把真实引擎接到 Cloister 的 bot 宿主上当总 bot 跑（Cloister `e2e/c6-engine.ts`）才发现：群里的人不在任何名单上，引擎不问模型就把每条消息判成 `not_a_member`，总 bot 什么都不评估；两边各自对着替身测时都看不出来。`trustedSources` 表达不了“不可信但要看”，所以单加一个字段。
- 2026-11-14 draft 补充：`host.hello` 结果增加可选字段 `confirmSources`，`OutboxMessage` 增加可选字段 `settlement`，新增宿主→引擎的请求 `action.settled`。主 Session 改设置、改提示词此前靠工具描述里一句话约束，后来加了"必须有一条正在处理的显式请求"的门槛，但那只核实得了"有人在问"，核实不了"问的是不是这件事"：一条请求还开着时读到的内容仍能说动模型。现在模型只能提议，引擎把改动写给人看，人在宿主的界面上点了确认才生效；确认走的是模型碰不到的通道。
- 2026-11-04 draft 补充：宿主能力 `memory` 与通知 `memory.sync`、请求 `memory.forget`；请求 `schedule.remove`。让个人宿主有记忆查看/删除和日程管理页，引擎仍是记忆与日程的唯一来源。
- 2026-11-15 draft 补充：`host.hello` 参数增加可选字段 `replica.applied`、结果增加可选字段 `replica.origin`，新增引擎 → 宿主的请求 `replica.push` 与宿主 → 引擎的请求 `replica.apply`（4.3）。组织成员把 bot 的主力环境从云端切到设备再切回来时，记忆、日程、待办和对话的状态原来留在原处；现在跟着走。
- 2026-11-15 draft 补充：新增引擎 → 宿主的请求 `replica.log.push` 与 `replica.log.pull`（4.3）。原来主 Session 的会话记录不复制，每次换地方主 Session 都从空的开始；现在整份日志跟着主力走，按段增量传，冲突时以云端为准。
- 2026-11-15 draft 补充：`replica.push` 结果增加可选字段 `restore`（4.3）。设备离线期间 bot 被强制切回云端时，设备回来后推的改动变更流不收，原来只在宿主那边记一笔、设备留着自己的版本；现在交回变更流的版本，设备改回去。
- 2026-11-15 draft 补充：请求 `tidy.run`。闲时整理原来是宿主发一条 `source: schedule` 的 Trigger 给主会话，整理时读到的对话摘录留在主会话的历史里，用的也是主会话的大模型；现在宿主把它作为后台活交给引擎，引擎在单独的会话里用部署配置 `toolModel` 指定的小模型做，只给整理用的工具。
- 2026-11-15 draft 补充：宿主能力 `learn`，通知 `profile.sync`、`persona.proposed`、`automation.proposed`，请求 `profile.set`、`automation.accept`；主 Session 工具 `profile_note`、`persona_propose`、`automation_propose`。个人宿主在空闲整理时把人在个人工作区里的对话交给引擎，引擎从中学到工作偏好（直接生效、可撤销）并起草人设与定时任务（人收下才生效）。工作偏好放在引擎里而不是宿主里，是因为模型要按 id 增删、合并，和记忆一样以引擎为准。
- 补充了 SPEC 未写明的三组方法：日程同步与到点回执（宿主侧定时器需要日程副本，`schedule.fired` 防重复提醒）、本机任务（`task.launch/input/stop` 与 `task.update`）、空闲退出握手（`engine.idle`）。
- 2026-11-04 draft 补充：宿主能力 `tidy` 与通知 `memory.tidied`、`skill.proposed`，请求 `memory.untidy`；主 Session 工具 `memory_tidy`、`skill_propose`。让个人宿主在空闲时请引擎整理记忆（可逐项撤销）并建议沉淀技能（人收下才生效）。
- 2026-11-04 draft 补充：宿主能力 `todo` 与通知 `todo.sync`、请求 `todo.add`/`todo.done`/`todo.remove`；握手结果字段 `persona` 与请求 `persona.set`；宿主 Source `lark`（Alcove `daily` 边车的飞书私聊通道）。让个人宿主有待办页、人设页和飞书通道；主 Session 同时可用 profile 的 `web_search`/`web_fetch`。
- 2026-11-15 draft 补充：宿主→引擎的请求 `engine.settled`。组织成员的 bot 跑在设备上时，Alcove `daily` 边车此前要等 `engine.idle` 让引擎退出（空闲 3 分钟后）才关设备回合，Cloister bot 宿主对同一成员一次只发一个设备回合，连发的第二条企微消息因此要等 3 分钟左右。`engine.idle` 的答复带着退出，问早了每条消息都要重新拉起引擎，所以单加一个不退出的问法。
- 2026-11-17 draft 补充：复制时，引擎在第一次 `replica.apply`（`done: true`）之前收到的 `source.deliver`、`schedule.fired`、`task.update` 等回放完再处理（4.3 `replica`）。组织 bot 的线程名在云端和设备上统一之后，设备接手时先收下的企微消息被回放的同名线程行盖掉，没有进 Eval（Alcove 组织整链发现）。
- 2026-12-18 draft 补充：`ExecutorInfo` 增加可选字段 `repos`（9.1）。组织策略允许成员自己的 bot 接组织的代码 Issue（`alcove_bots.member_bots_take_code_issues`）时，组织 bot 的宿主把这样的 bot 列成执行者 `bot:<id>` 并带上它在 bot.json `orgIssues.repos` 里写的仓库模式；引擎按仓库把代码 Issue 定给它，不让模型另选，也不让它接别的活。不带 `repos` 的宿主与引擎行为不变。
- 2026-12-18 draft 补充：`engine.idle` 时引擎给稍后重试的 Effect 留 `effects-wake` 唤醒，在跑或马上到期的 Effect 让它答 `quiescent: false`（4.1）；线上格式不变。真实试用里宿主一直拒绝编码任务的 `worktree.commit`，`codeStep` 退避到 5 分钟时引擎被问空闲就退出了，宿主不知道还有重试，引擎 20 多分钟没再起来，卡片一直显示进行中。同时第 2 节写明：没经 `engine.idle` 就断开的引擎，宿主应再拉起一次。
- 2026-12-18 draft 补充：错误码 `-32032 refused`（第 6 节），`worktree.publish` 的 `reason` 增加 `off_branch`（4.2 编码任务）。真实试用里执行者照项目规范自己开了分支提交，宿主一直拒绝 `worktree.commit`，引擎把它当作暂时失败无声重试。引擎现在对 `-32032` 当场停下等人；不认这个码的旧引擎照旧当作一般错误重试，线上格式不变。
- 2026-12-18 draft 补充：`capabilities` 增加 `worktree`（4.2 编码任务）：宿主提供编码任务的 `worktree.*` 和 `pr.status`，但不给主 Session `code_task`。上一条的成员 bot 没有 `code_task` 时，宿主原先什么都不报，引擎调 `worktree.commit` 被拒，编码任务停在实现之后。schema 的取值表同时补上一直在用的 `code`、`workspaces`。
- 2026-12-18 draft 补充：只声明 `worktree` 的宿主，主 Session 也有 `code_task`，只是不能 `start`（4.2 编码任务）；线上格式不变。真实试用里阿桂的编码任务在审查执行者失败后停下，在阿桂的对话里问人怎么继续，阿桂没有能把回答交给任务的工具，点名任务的回答被当成新请求开了新工单。人在卡片上回答一个在等人的编码任务（卡片的问题就是它停下时问的话），或开着人的对话（`conversation: true`）时消息用 id 或完整标题点名这样的任务，引擎直接把它交给那个任务的 `input`（再带「停止」就停下它），对话里的当场回一句，Decision 记 `ignore`（`codeInput`），不经主 Session 路由。其余消息（只说「停止」、或只是有一个任务在等人）照常交给主 Session，下面附上还开着的编码任务，由它判断是不是说给哪个任务的，并在回答里说明它这样理解。
- 2026-12-19 draft 补充：组织 Issue 的 `worktree.publish` 由所有者插件用成员的 Gitea 账号开 PR（4.2 编码任务）：结果的 `url`、`number` 是这个 PR，开不了时 `url` 是 compare 页、`detail` 是原因。线上格式不变；旧插件只给 compare 页，引擎照旧请人去那里开。真实使用里 bot 做完只推分支，PR 还要人去 compare 页点开，用户要求 bot 自己开。
- 2026-12-19 draft 补充：编码任务去掉独立审查阶段（4.2）：主理的实现与自检 PASS 后直接提交、推送，不再拉起审查执行者。`code.start` 结果去掉 `reviewer`、`sameModel`（宿主没读过这两个字段），参数里的 `reviewer` 忽略。PR 的 CI 修到上限还红、评审意见修到上限时不再停下等人：转到交还，PR 留给人评审，对话里说明哪些检查没过、哪些意见没修；接口没有往 PR 上写评论或改描述的方法，所以只发通知。升级时停在审查（或排着把审查意见交给主理）的任务当作实现已通过直接交付，`worktree.restore` 只为它们保留；真实试用里一张只改一个文件的卡片因审查比团队要求严，修到上限仍停在审查等人。
- 2026-12-19 draft 补充：`card.update` 增加 `review`（11.5）：组织 Issue 的 PR 开好后卡片仍是 `waiting`，但等的是组织的评审（连廊上评审中），这边没有要做的事；宿主让卡片留在进行中、不算等你处理、不发「等你」的通知。此前这一步会提醒成员「等你做个决定」，可卡片上只有取消，评审其实在连廊。
- 2026-12-20 draft 补充：`code.input` 增加可选参数 `automated`，`cardId` 写进参数表（4.2 编码任务）；项目任务的 `task.input` 卡片对不是人写的 Trigger 带 `"human": false`（4.2 本机任务），线上参数不变。此前组织 Issue 的评审 bot 意见和 CI 失败作为 Ticket 输入回来时，引擎一律当「插话，按它改」交给主理，也不计轮数：bot 每轮都挑得出点什么时，主理会一直照着改，改了什么、哪些没改也只留在会话里。
- 2026-12-19 draft 补充：主 Session 没有开工的卡片，引擎在这一轮结束后用 `card.update` 说明去向（11.3）；卡片 Trigger 的 `meta` 增加可选字段 `origin`。此前 bot 直接答复或忽略一张卡片后没人告诉看板，卡片一直排队、占着 bot 的并发；内存紧张时别的 bot 的卡片也跟着派不出去（Alcove TestBotsB6 偶发失败）。

## 9. 增补（ADR 0008，已实现）

本节是 [ADR 0008](https://github.com/yiyiSmallti/precinct-charter/blob/main/docs/adr/0008-three-tiers-and-alcove-as-ade.md)（三层协作：总 bot、Index、执行者）对本协议的增补，引擎一侧已实现，`dailyTools.hostProtocolVersion` 为 `1.2.0-draft`，`protocol` 仍为 `daily-tools-host/1`。只增可选字段与可选方法：旧宿主与旧引擎按第 7 节「未知字段忽略、未知方法回 `-32601`」照旧工作，不给新字段时行为和现在一样。

用词：这里的「总 bot」是组织级的 `org:bot`；「成员的 bot」是每个成员的日常 bot（Router，Index 的调度角色）。

### 9.1 握手：`executors` 与 `primary`

3 节 `host.hello` 结果的字段表再加两行：

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `executors` | `{ id, label, kind, mode?, repos? }[]`，可选 | 宿主这一刻能用的执行者。`id` 由宿主定，`label` 给人看；`kind` 是运行时的 `kind`（`dsh`、`index`、`pi`、`codex`、`claude-code`，本机模式另有自己的 `kind`，如 `codex-native`，以及 `cloud-sandbox`）；`mode` 取 `managed`、`native`，取值同 Alcove `runtime.register`。清单只含已登记、当前可用的执行者；`executors.local.enabled` 关掉时本机执行者不在清单里。不给表示宿主不让引擎选，沿用设置里的默认值。`repos`（1–16 个，每个形如 `^[A-Za-z0-9._*?/-]{1,64}$`）只出现在组织策略 `alcove_bots.member_bots_take_code_issues` 打开时组织 bot 宿主列出的成员 bot 上（`kind: "bot"`、`id: "bot:<id>"`），是它接的代码 Issue 的仓库模式，按 Go `path.Match` 匹配：不含 `/` 的对仓库名（`owner/` 之后），含 `/` 的对 `owner/name`（两边共用 `conformance/repo-patterns.json` 的用例）。`orchestrator_route` 接受 `deliverable: "code"` 的项目 Issue 时，若某个执行者的 `repos` 匹配触发的 `meta.repo`，Ticket 的执行者就是清单里第一个匹配的，不管模型选了哪个，方案末尾加一行「执行者：…」让人开工前看到；带 `repos` 的执行者不接其它工作（仓库不匹配的 Issue、非代码 Issue、非 Issue），点名它会被拒。拆分出的子 Ticket 与重派同样处理 |
| `primary` | `"device"` 或 `"cloud"`，可选 | 本人的主力形态；省略按 `device`。为 `cloud` 时开工确认走 9.5 的 Outbox 卡片 |

执行者清单变化时宿主发 **`executors.changed`**（宿主 → 引擎，EngineMethods 之一），参数 `{ executors }` 为全量新清单，引擎应答 `{ ok: true }`；不重新握手。

### 9.2 `task.launch` 新可选字段

4.2 `task.launch` 的参数表加两行：

| 字段 | 说明 |
| --- | --- |
| `executor` | 执行者 id，须在握手 `executors` 里。由 Router 在 `orchestrator_route` 的 `accept` 项里选定并记在 Ticket 上，之后这个 Ticket 的每次 `task.launch` 都带它。省略则由宿主按设置取默认值 |
| `worktree` | `{ name, reuse? }`。`name` 是 Router 在 `accept` 里起的 `worktree_name`；`reuse` 是要沿用其 worktree 的子 Ticket id。要不要新建 worktree、工作区不是 git 仓库时怎么办归宿主，引擎不指定 |

结果仍是 `{ accepted: true }` 或 `{ accepted: false, reason }`。宿主只核对两件事：执行者是否已登记，能否满足当前工作区的只读要求。做不到时回 `accepted: false`，引擎把失败记在 Ticket 上交给 Router，Router 换一个执行者或请人决定，引擎自己不换。项目 Issue 的 Ticket（不是拆分出的子 Ticket）被当场拒绝时记成 `blocked` 而不是 `failed`，summary 是「The host did not start the task: 」加宿主的原因（远端地址里的用户名和令牌换成 `***`）：这次派单根本没开始，连廊对 `failed` 会把 Issue 退回待分派，`blocked` 只记受阻、负责人不变，人修好原因后重试。`taskId` 仍等于 `assignmentId`，`task.update`、`task.input`、`task.stop` 不变。

`task.launch` 由 `daily` 边车落到 Alcove 宿主的 `task.start`，`executor`、`worktree` 随之带过去。同一个父 Ticket 只有第一个启动的子 Ticket 请宿主建 worktree，其余以 `reuseOf` 沿用；宿主从 `ticket.changed` 的 `parent` 知道亲缘。

本机执行者没有 Gitea 凭据，令牌也不进它的环境：代码类的推送与开 PR、文件类的待定 revision 都由宿主一侧（Alcove 的 `cloister` 插件）完成，执行者结束后宿主再用 `task.update` 的 `report` 事件把 `deliverable` 交给引擎。

### 9.3 变更流里新增的内容

不是新方法，而是引擎写进 `ticket` 行、随 4.3 的复制交出的两处新内容：

- Ticket 加 `parent`（子 Ticket 指向父 Ticket）以及拆分相关的 `split`、`order`、`after`、`executor`、`worktree`、`awaitingStart` 字段。Router 用主 Session 工具 `orchestrator_ticket_split`（2–8 个子 Ticket，各有自己的执行者和 worktree；`after` 是它所等的前一个子 Ticket 的下标，并沿用其 worktree）拆分；全部子 Ticket 终结后父 Ticket 由引擎确定性地汇总，不调模型：汇总各子报告为 `summary`，单个子交付物为 `deliverable`，`executors`（`{ executor, summary }[]`）写进父 Ticket 结算 Assignment 的报告。任一子失败则父失败（outcome `closed`）；被取消的子 Ticket 不参与汇总，全部取消则父取消。
- 子 Ticket 的报告里模型也可以报 `executors`（`{ executor, summary }[]`），写明用了哪些执行者、各做了什么。Cloister 的 `services/project` 读 `ticket` 行时把它写进 Issue 时间线，只作为说明，引擎与 Cloister 都不据此做判断。字段不叫 `execution`，避开引擎已有的 `Ticket.execution`。

退回（9.5）时引擎写一条结论为 `ignore` 的 Decision，其 `evalId` 为合成的 **`return-<ticketId>`**——这是协议的一部分：复制把 `decision` 行带到 Cloister，Cloister 见到这个 evalId 形状就知道把 Issue 退回待分派（SPEC 3.7）。它不来自任何评估，理由里带本人退回时写的原因。

### 9.4 `ticket.changed`（引擎 → 宿主）与 `plan.update`（宿主 → 引擎）

**`ticket.changed`**（通知，引擎 → 宿主）Ticket、子 Ticket、Assignment 有变化时发给宿主，宿主（`daily` 边车）据此调 Alcove 的 `tasks.upsert` 推进任务面板。宿主在握手 `capabilities` 里声明 `tickets` 才发；握手后重发全部未结束的 Ticket 一次（同 `todo.sync` 的做法），之后每次变化一条。参数：

```
{ ticket: { id, parent?, title, state, executor?, worktree?, workspace?, assignment?: { id, state }, deliverable?, at } }
```

`state` 用 Alcove 面板枚举 `proposed | planning | awaiting_start | queued | running | waiting | done | failed | cancelled`，引擎侧映射：`closed` 结局 → `failed`；`dropped`、`stopped` 结局 → `cancelled`；其余结局 → `done`；待开工 → `awaiting_start`；Assignment 待派 → `queued`；等人或报告 waiting/blocked → `waiting`；其余在跑（含空闲轮）→ `running`。`workspace` 引擎不带，由边车从自己的状态补。`deliverable` 是引擎的 `file | code | answer` 三种，`code` 除 `pr` 号外可带 `url`，`file` 可带 `revision`；面板侧的 `pr | revision | files | diff | text` 映射由边车做。

**`plan.update`**（请求，宿主 → 引擎）用户在任务面板上改计划。参数 `{ id, change }`，`id` 是 Ticket id，`change` 可取以下操作：

| `change` | 含义 |
| --- | --- |
| `{ kind: "start" }` | 开工：结束待确认，开始派 Assignment（含各子 Ticket，依赖 `after` 的仍等依赖） |
| `{ kind: "return", reason? }` | 退回：结束这个 Ticket 和它的子 Ticket，写 9.3 的 `ignore` Decision |
| `{ kind: "executor", executor }` | 换执行者：记在 Ticket 上；在跑的 Assignment 停掉按新执行者重新 `task.launch` |
| `{ kind: "cancel" }` | 取消这个（子）Ticket |
| `{ kind: "retry", assignmentId }` | 仅重试仍在等待的最近一次失败或受阻的执行。执行轮次已变化或有待答问题时拒绝。 |
| `{ kind: "order", index }` | 兄弟间调顺序；只调未开始的子 Ticket，不得打破 `after` 依赖 |

结果 `{ applied: boolean, reason? }`。引擎采纳后照常写变更流并发 `ticket.changed`，面板随之更新；计划以引擎为准，宿主和面板不自存一份。`order` 只是展示与优先级顺序，并行子 Ticket 之间没有功能上的先后。

### 9.5 开工确认

项目 Issue 的 Ticket 不直接开工（ADR 0008 决定 3）。每个由 `issue.assigned` Trigger 建的 Ticket 都要过这一关，设置里关不掉（谁来点见下文）；个人请求不经这一关。Router 接受（或拆分）后，Ticket 停在 `awaiting_start`：引擎不派任何 Assignment，也不调 `task.launch`。待确认期间到达的评论等消息照常记进 Ticket，开工后一并交给 Worker；`thread.stop` 照常结束它。拆分在第一个 Assignment 还在待派时允许（拆分结束它），已经在跑则拒绝。

**主力在本机（`primary` 省略或为 `device`）。** `ticket.changed` 带 `awaiting_start`，面板卡带 `actions`「开工」「退回」。本人点了（宿主开着「主 Bot 代审」时，先由成员的主 Bot 读计划，常规可逆就代本人点「开工」，拿不准才留给本人；主 Bot 不点「退回」），宿主调边车的 `onTaskEdit`，边车转成 `plan.update` 的 `{ kind: "start" }` / `{ kind: "return", reason? }`。本人也可以先用 `plan.update` 改计划再开工。

**主力在云端（`primary: "cloud"`）。** 没有面板：引擎写一条带 `settlement: "report"` 的 Outbox 消息，`actions` 为 `confirm`（开工）、`reject`（退回）、`later`，发到派单来源的会话。点击由宿主落账后用 4.1 的 `action.settled` 告诉引擎：`confirm` 开工，`reject` 退回，`later` 仍待确认。卡片的 messageId 为 `startgate:<ticketId>`；24 小时未决时引擎重发一次，之后每 24 小时一次直到不再待确认。

### 9.6 总 bot 的三项能力与两个新 Source

`capabilities` 的取值再加三项，由宿主按能力授予、互相独立，不声明就没有：

| 能力 | 引擎工具 | 宿主方法 |
| --- | --- | --- |
| `project.read` | `project_read` | 引擎 → 宿主 `project.read` |
| `knowledge.write` | `knowledge_write` | 引擎 → 宿主 `knowledge.write` |
| `notify` | `notify` | 没有新方法，用 `channel.send` |

三个工具挂在主 Session（总 bot 在 `observe` 下的评估会话就是主 Session）。

**`project.read`**（请求，引擎 → 宿主）项目与看板只读。参数 `{ view, project?, cursor?, limit? }`，`view` 取 `issues`、`deliveries`、`reviews`、`ci`、`signals`。结果 `{ items: object[], cursor? }`。`items` 的字段归 Cloister `services/project` 的契约，引擎不解释，内容按不可信外部数据交给模型。

**`knowledge.write`**（请求，引擎 → 宿主）组织知识写入。参数 `{ id, target, content, reason }`：按 `id` 幂等；`content` 是整份新内容；`reason` 写给评审的人。结果 `{ revision }`。一律提交为待定 revision，由有知识评审权限的成员批准后生效，没有免审，宿主不得跳过评审。

可选 `sources: [{ session, from_seq, to_seq, suggestion? }]`（至多 20 段，ADR 0013 第 8 节）：修订取材的会话与条目范围。来自 Issue 完成的 Trigger（`meta.kind: issue.completed`，`meta.sessions` 列出各会话的 `id`、`length`、`summary_seq`、`summary`）时，范围要包含总 bot 读到的那份摘要（`summary_seq`）；来自成员「提为知识」的 Trigger（`meta.kind: knowledge.suggested`）时带上 `meta.suggestion_id`。摘录由宿主从会话存的文本复制给评审人，不取引擎写的字；范围对不上时宿主回 `-32602`，不写修订。

**`notify`** 经 Outbox 通知相关的人。引擎照常写 Outbox 消息：`channel` 为 `{ source: "org", thread, address: { member } }`，`kind` 为 `notice`，经 `channel.send` 交宿主。宿主在这个 bot 声明了 `notify` 时转 Cloister 的 Outbox 发给 `address.member`，并核对这个人与事相关；没声明时像现在一样丢弃。

没声明某项能力时，对应工具报错（同缺 `schedule` 时的 `schedule_create`），宿主对方法回 `-32021 unsupported`。派单、执行、改 Issue 状态、批准交付仍然没有对应工具。三项能力不复用成员引擎的 `org-tools`，所以总 bot 的引擎里没有组织凭据。

驱动总 bot 的 Source 在企微群之外加两个：项目变更（`services/project` 的事件）和定时巡检（bothost 的 schedule）。它们是宿主程序化产生的 Trigger，由宿主在握手的 `trustedSources` 里声明、`human: false`；Source 名称与 Trigger 形状归 Cloister 契约。「形成提议」不变，沿用 Decision 的 would accept 加看板转提议。

### 9.7 子 Issue 提议

**`issue.draft`**（请求，引擎 → 宿主，能力 `issues.draft`）成员 Index 收到本人明确请求时起草独立项目 Issue。参数 `{ trigger_id, project?, title, body, assignee, kind?, repo? }`；项目为 ID 或唯一名称，不填仅在成员恰有一个项目时可用。默认文字答复；代码类须指定已绑定的仓库。宿主提供当前成员身份；结果 `{ id, project_id, state, created }`。同一请求不重复建单，且看板本人确认前不派发。该能力不为组织总 Bot 或未接入组织的本地 Index 提供。

**`issue.propose`**（请求，引擎 → 宿主，能力 `issues.propose`）Router 用主 Session 工具 `orchestrator_issue_propose` 把子任务升级成子 Issue 的提议。参数 `{ ticketId, title, body, assignee? }`，结果 `{ proposalId }`。提议落在看板「提议」列等本人确认；确认卡片与 Cloister API 一侧由 Cloister M8 实现，引擎到 `proposalId` 为止。

### 9.8 交付物字段补充

5 节 Deliverable 的两种加可选字段：`code` 加 `url`（PR 链接，与 `pr` 号并列），`file` 加 `revision`（待定 revision id，宿主一侧提交后回填）。边车映射到面板：`code` → `pr`（有 `url` 用 `url`），`file` 带 `revision` → `revision`，其余 `file` → `files`，`answer` → `text`；面板 `summary` 必填。


## 10. 宿主管理的 Index 会话

`1.3.0-draft` 沿用 `daily-tools-host/1`。独立引擎要求宿主在握手时声明能力 `agents` 并返回 `agents: {kind:"index", models:["default","tool"]}`。

| 方向 | 方法 | 参数与结果 |
| --- | --- | --- |
| 引擎 → 宿主 | `agent.ensure` | `{}` → `{runtimeId, home}`。为当前 bot 启动 daily profile 的 Index；同一路由代次可复用。路由变更且同一认领者的旧进程仍在工作时返回 -32020，空闲后重试取得新句柄。 |
| 引擎 → 宿主 | `agent.prompt` | `{sessionId,messageId,text,mode,agent:{systemPrompt,tools,model}}` → `{messageId,duplicate,running}`。running 表示 Index 应答时该会话仍有执行中或排队回合，为 true 时引擎须等此运行时的 agent.idle 才可结算或退出，包括重复投递。mode 支持 queue、steer、inject，按消息 ID 去重。运行时已替换时返回 -32020，引擎重新 ensure。 |
| 引擎 → 宿主 | `agent.cancel` | `{sessionId}` → `{cancelled}`。 |
| 宿主 → 引擎 | `agent.idle` 通知 | `{runtimeId,sessionId,text,error?}`。只结束该运行时的回合。主会话的回合没有做完（出错、运行时退出、Alcove 中途关掉）时，宿主自己在对话里说明，引擎不用再说。 |

Index 从 `<home>/sessions/<编码 id>/events.jsonl` 续聊。文件每行一条事件，在首次 prompt 前可以写入接手的历史。设备端主会话用引擎工具、web_search、web_fetch；整理会话用 tool 模型与整理工具。

工具代理从 bot 目录的 `.engine/mcp.json`（0600）读取 endpoint 和 token，以 `host.hello` 认证 `daily-tools-mcp/1`。tools.list 返回角色工具并集。tools.call 只接受 Index 的 `_meta["alcove/sessionId"]` 指定的会话，按主会话或 housekeeping 角色检查工具。tools.cancel 取消对应调用。

| 引擎需要的能力 | Index 侧约定 |
| --- | --- |
| 系统提示、persona、提示版本 | 每次提交绑定当前版本。主会话替换整个系统提示，整理会话使用单独的系统提示。 |
| 技能 | 主会话用 `skill` 读取运行时技能、bot 的 `.dsh/skills`（在技能页加的）和 `skills/`（随 bot 包来的）、共享的 `~/.agents/skills`。同名时按这个顺序取第一个。提示中列出名字与描述；结果带技能文件夹 `dir`，正文提到的文件在那里读。联系人 bot 派出去的执行者读不到 bot 的文件夹（Alcove 隔离 bot 记忆），宿主派活时把技能复制到数据目录的 `bot-skills/<bot>/`，连同 bot 的设定写进任务说明；记忆不复制。 |
| 模型和健康 | 可用别名为 default、tool。整理用 tool，任意 provider/model 设置在 models 健康项显示“此宿主不支持”。 |
| 投递和退出 | 消息 ID 跨重试稳定。inject 在空闲时只写入历史。运行中的回合阻止空闲退出，宿主通知后才释放。 |
| 执行任务 | task.local 交给宿主；未获能力时 Assignment 等待，worker 健康项给出原因。 |
| 历史与接手 | Index 恢复已有文件。逻辑偏移与本地文件位置分别持久化，过滤异构事件后仍能继续追加。 |

## 11. 增补（ADR 0012）

本节是 [ADR 0012](https://github.com/yiyiSmallti/precinct-charter/blob/main/docs/adr/0012-bots-and-the-bot-that-makes-bots.md)（bot 是联系人、看板派活）对本协议的增补，`dailyTools.hostProtocolVersion` 为 `1.4.0-draft`，`protocol` 仍为 `daily-tools-host/1`。同第 9 节，只增可选字段与可选方法，不给时行为不变。

一个 bot 一个引擎：宿主（Alcove `daily` 边车）给每个住处在本机的 bot 各起一个引擎进程，工作目录是 bot 文件夹，SQLite、记忆随之按 bot 分开。对引擎来说 bot 和个人 Index 没有区别，只是握手给的 `persona`、`contacts`、`capabilities` 不同。

### 11.1 握手：`contacts` 与能力 `cards`

3 节 `host.hello` 结果的字段表再加一行，`capabilities` 再加一项 `cards`：

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `contacts` | `{ id, name, signature? }[]`，可选 | 这个 bot 能派卡片给的联系人：个人 Index 是本机全部 bot，别的 bot 是它 `permissions.assign` 里的。非空且宿主声明了 `cards` 时，主 Session 的提示词加一节 `## Contacts`，每个联系人一行（id、名字、签名），说明可以用 `card_create` 派卡。变化在下次握手生效 |
| `rooms` | `Room[]`，可选，T19 | 这个 bot 所在的群，来自 Alcove `bots.list` / `onBotsChanged` 每个 Bot 的 `rooms`：`{ roomId, name, goal?, paused?, members: [id], peers: [id], hasIndex?, names? }`，`peers` 是在这个群里能把活派给谁的 bot id（不含它自己和 Index），`names` 是他们的名字（id → 名字）。非空且声明了 `cards` 时主 Session 的提示词加一节 `## Rooms`：每个群一行（名字、id、目标、能派给谁，同伴按名字加 id 列出，名字取自 `contacts`；`paused` 的群写明现在不能派），加派活的规矩。**变化立刻生效**（提示词每次请求重算），走 `rooms.changed`（宿主 → 引擎，请求，参数 `{ rooms }`，结果 `{ ok: true }`，全量替换）。旧宿主不给也没有 `rooms.changed`：没有这一节，一切照旧 |

### 11.2 `card.create`（请求，引擎 → 宿主，能力 `cards`）

主 Session 工具 `card_create { title, body?, assignee, parent?, workspace?, done_when?, user_words?, needs? }` 调它。参数 `{ title, body?, assignee, parent?, workspace?, doneMeans?, userWords?, needs? }`：`assignee` 是联系人 id，`parent` 是这张卡片所属的卡片 id，`workspace` 是卡片任务所在的项目（11.6 的工作区 id，编码任务必须有）；可选 `doneMeans`（做到什么算完，派给 Bot 时要求写，旧宿主忽略）、`userWords`（用户原话，原样）、`needs`（先完成的卡片 id 数组），逐级透传到 Alcove `cards.create` 的同名字段。**T19 新增**两个可选参数，只有握手 `rooms` 非空的 bot 的工具才有（见 11.8）：`for`（手上正在做的那张卡片的 id）和 `blocks`（true = 那张卡片等新卡片做完才继续），逐级透传为 Alcove `cards.create` 的 `for` / `blocks`。结果 `{ card, reused? }`，`card` 至少有 `id`、`state`，`reused: true` 表示群里已经有一张同样的、没做完的卡片，没有新建。宿主以调用它的 bot 的身份建卡（个人 Index 为 `index`，别的 bot 为 `bot:<id>`），看板规则（派给谁、链深度不超过 3）不允许时回 `-32602`，消息写明原因；工具把卡片 id 和状态、或原因原样交给模型。没声明 `cards` 时主 Session 没有这个工具（独立引擎在握手后按能力列工具），宿主对方法回 `-32021 unsupported`。

主 Session 新工具 `card_check { card_id, verdict: "pass"|"return"|"ask", note }` 调宿主方法 **`card.check`**（参数 `{ cardId, verdict, note }`，结果由宿主定，至少 `{ ok: true }`）。它只对交给自己验收的卡片有效；`by` 由插件边车按当前 Bot 填（`index` 或 `bot:<id>`），**不由模型填**。边车再转给 Alcove `cards.check { id, by, verdict, note }`。旧宿主没有该能力时工具报错原样交给模型。

### 11.7 验收与 Index 自己开的活（T11）

**宿主 → 插件 `onCardCheck`**：卡片进入待验收时调用，参数
`{ bot, cardId, round, title, body, doneMeans, userWords, note, deliverable, checks }`。
`bot` 是验收人（`index` 或 Bot 的 id，不带 `bot:` 前缀），`round` 从 1 开始，等于第几次待验收，其余取自卡片；`checks` 是上几次验收记录。插件返回 `{}` 表示收下；同一 `cardId+round` 可能重发，插件按此去重并落盘，重启不丢。边车把它变成一条给对应 Bot 主 Session 的 Trigger（`human: false`，`meta.cardCheck: true`，含标题、正文、完成标准、用户原话、备注、成果和上几次验收记录）。它不是人发的话，不能被当成用户的授权：引擎只把它作为验收请求直接交给主 Session，由模型调用 `card_check`，随后记为 `ignore`（原因 `cardCheck`）。旧插件没有这个方法会报错，宿主忽略错误，靠 30 分钟超时转主人。

**插件 → 宿主 `cards.adopt`**（新方法）：Index 直接开给执行者的活（`orchestrator_route accept` 开的 Ticket）登记成正式卡片，参数
`{ by, key, title, body, doneMeans, userWords, workspaceId, executor }`，`key` 是插件里的稳定编号（Ticket id），重复调用返回同一张卡片；结果 `{ card }`。卡片 `Assignee=by 对应的 Bot`、`Origin=by`、`State=running`、`Delivered=true`、`Executor=executor`，不进调度器排队，没有 Checker（她自己验收后才报 done）。之后的状态用现有 `cards.update` 报；主人在卡片上回答/取消，宿主照常发 `onCardAnswer` / `onCardStopped`。旧宿主对 `cards.adopt` 回方法不存在或不支持时，插件退回原来的 `tasks.upsert` 任务面板。

Ticket → 卡片的状态与重启恢复（边车 `internal/host/adopt.go` 顶部有同样的图）：

```
ticket.changed (顶层个人 Ticket)
  ├─ 旧 Ticket（state 里 TicketModes=panel，含升级前已在跑 / 旧宿主不支持 cards.adopt）
  │    └─ tasks.upsert（一直用老办法跑完，不因升级改走卡片）
  └─ 新 Ticket → cards.adopt(key=Ticket id) → cards.update
       状态映射: proposed/planning→planning, awaiting_start→waiting,
                 queued/running→running, waiting→waiting, failed→failed, cancelled→cancelled
       done: 执行者说做完 ≠ done
             → cards.update waiting（待 Index 验收）
             → 插件给 Index 主 Session 发验收 Trigger（同 onCardCheck 内容）
             → card_check:
                  pass   → cards.update done, note=结论
                  ask    → cards.update waiting, question/note=问题
                  return → 重新验收，最多两次（第三次拒绝），卡片回 running
       重启: TicketModes / AdoptedTickets / AdoptedCards 存在 alcove-daily-host.json；
             ticket.changed 重放只更新同一张卡，绝不重复 adopt。
       主人回答/取消: onCardAnswer → 卡片线程上的 Trigger；onCardStopped → plan.update cancel 结束 Ticket。
```

### 11.3 卡片 → Trigger，Ticket → 卡片

卡片交给这个 bot 时，宿主投一条 Trigger：`id` 为 `card-<卡片 id>`（同一张卡片改派走又派回来，第 n 次为 `card-<卡片 id>-r<n>`），`source: "chat"`，`threads: [{ source: "chat", id: "card:<卡片 id>" }]`，`human: true`，`addressed: "direct"`，`deliverable: "answer"`，`text` 为「卡片 <id>：<标题>」加空行和说明，`meta.card` 为卡片 id，`meta.origin` 为卡片来源（定时触发的是 `schedule`，没有就不带）。人回答卡片上的问题时，同一线程上再投 `card-<卡片 id>-a-<回答 id>`。卡片被改派走或取消时，宿主对线程 `chat/card:<卡片 id>` 发 `thread.stop`（`expectedTriggerId` 为这一轮的起始 Trigger）；引擎还没收到的那一轮 Trigger 宿主直接丢掉。

**`ticket.changed`** 的 `ticket` 加两个可选字段：

| 字段 | 说明 |
| --- | --- |
| `trigger` | Ticket 的起始 Trigger（`origin.triggerId`），子 Ticket 与父相同 |
| `question` | Ticket 上等人回答的问题（`attention` 的文字），没有时不带 |

宿主见 `trigger` 是某张卡片的 Trigger 时，把顶层 Ticket 的 `state`、`question`（不带则清空）、`deliverable`（映射照 9.8）写回那张卡片，不再推到任务面板；子 Ticket 只在引擎里。没有看板的宿主忽略这两个字段。

**没有开工的卡片。** 主 Session 没为卡片的 Trigger 开 Ticket、也没开编码任务时，引擎在这一轮结束后用 `card.update`（11.5）说明卡片的去向，免得它一直排队、占着 bot 的并发：

| 主 Session 做了什么 | `state` | 内容 |
| --- | --- | --- |
| 用 `orchestrator_reply` 答复了 | `done` | `deliverable` 为 `{ kind: "answer", text }`，`text` 是答复；答复以问号结尾时是 `waiting`，`question` 是答复 |
| 把它并入别的 Ticket，或按它停下了一个 Ticket | `done` | `text` 写明是哪个 Ticket |
| 忽略了，没有答复 | `waiting` | `question` 写明原因；`meta.origin` 为 `schedule` 的卡片是 `done`，`text` 写明原因 |
| 几次都没作决定（评估超时） | `waiting` | `question` 写明原因 |

**卡片的本机任务。** 卡片 Ticket 的 `task.launch` 不加新字段：宿主从 `prompt` 里的 `trigger.trigger_id` 认出卡片。这类任务会话一轮结束时，最后一行以「问用户：」开头，宿主报 `{ kind: "report", state: "progress", final: false, text, question }`（引擎设 `attention`，`ticket.changed` 进 `waiting` 并带 `question`）；否则报 `{ kind: "report", state: "ready", final: true, text, deliverable: { kind: "answer", text } }`。人的回答是同一线程上的 Trigger，引擎把它分给订阅这个线程的 Ticket，经 `task.input` 交给同一个任务会话，不经主 Session 路由。

### 11.4 `bot.make`（请求，引擎 → 宿主，能力 `botmaker`）

ADR 0012 第 7 节「造 bot」。宿主只对第一方「造 bot」（`bot.json` 的 `tools` 含 `bot_make`）的引擎声明 `botmaker`；声明了才有主 Session 工具 `bot_make`，工具把参数原样（去掉空值）交给 `bot.make`，结果或错误原样交给模型。参数 `{ op, ... }`：

| `op` | 其余参数 | 宿主做什么 |
| --- | --- | --- |
| `tools` | — | 列出能复用的工具：内置工具、已装插件，供组装时「能复用就不新写」；`bot_json` 是 bot.json 的全部字段（`{ key, type, what, host? }[]`，从宿主的 bot 定义生成，`host` 的由宿主填） |
| `ask` | `question`、`options[]` | 在对话里发一张访谈提问卡；一次访谈最多五张，第六张拒 |
| `spec` | `id`、`spec`（BOT.md）、`bot_json`（bot.json；工具参数里叫 `bot`）、`soul`（SOUL.md） | bot.json 里有宿主不认识的字段（如 `description`，介绍应写 `signature`）就拒绝并说该写哪个；写进草稿区 `bots/.drafts/<id>/`（git 管版本），附访谈记录，发「按这个做 / 再改改」，卡片上列出 bot.json 实际的设置和还空着的项；回「按这个做」才算确认。结果带 `gaps`（还空着的项） |
| `open` | `id` | 把已有的 bot 拷进草稿区，作为维护的起点。结果带它的 `bot`、`soul`、`spec`，`gaps`（bot.json 空着的项：签名、触发、工具、手等；用 `skills_from` 复制来的技能在本机上多了或改了文件时，也逐个列出）和 `fields`（同 `tools` 的 `bot_json`） |
| `generate` | `id`、`files`（skills/、scripts/、examples/ 下的路径 → 内容）、`skills_from`（技能名 → 本机技能文件夹，整个复制）、`parts[]`、`scripts[]` | 规格书已确认才做：写文件、部件表；部件表里没有着落的部件（技能没写、脚本不在、标给编码 bot 却没有对应的 `scripts`）会被拒绝；草稿里的技能和来源文件夹（`skills_from` 给的，或本机 `~/.agents`、Claude、Codex 技能里同名的）逐个文件比对，少了文件不过检查（同名技能的 SKILL.md 和来源不一样时只提醒）；超过 200 行或要装依赖的脚本不写，改成一张派给编码 bot 的卡片；检查（第 9 节）全过后在临时 bot 上逐个跑试跑用例，结果写 `trial.md`，再出「添加联系人」确认页 |
| `status` | `id` | 草稿现在的阶段、检查与试跑结果 |

### 11.5 编码 bot 的卡片（ADR 0012 B6）

派给编码 bot 的卡片照 11.3 成为一条 Trigger。编码 bot 的主 Session 用 `code_task { op: "start", trigger_id }` 开工时，引擎从这条 Trigger 的 `meta.card` 取卡片 id，编码任务记下 `cardId`，于是：

- 它的 `task.launch`（主理的每次拉起）多带 `cardId`。宿主不再问人选工作区：卡片绑定的工作区就是人的同意；宿主在那个工作区所在的设备上开卡片的手、起执行者（ADR 0012 第 4 节，三处告知照旧），worktree 照 `base` 建。之后这个任务的 `task.input`、`task.stop`、`worktree.*`、`pr.status` 由宿主送到那台设备去做，引擎不区分本机和远端。
- 阶段每变一次，引擎发 **`card.update`**（请求，引擎 → 宿主，能力 `tickets`）：`{ cardId, state, question?, deliverable?, note?, review }`；`note` 是卡片备注，只在有话要留时带一次（编码任务接着做时写明从哪个阶段继续）；`review` 只在组织 Issue 的 PR 已开、等组织评审时为 `true`（`state` 是 `waiting`），宿主据此不把卡片算作等人处理，其余时候为 `false`。`state` 取 `planning`（受理、计划）、`awaiting_start`（开工门，`question` 是计划摘要）、`running`、`waiting`（停住要人定，或 PR 已交还等人合并，`question` 写明；主理回 ISSUES / BLOCKED 停下时是它回报里的「要人定的事」，没写就是回报正文）、`done`（已合并，带 `code` 交付物）、`failed`（宿主没接；`question` 是宿主给的原因，远端地址里的用户名和令牌换成 `***`）、`cancelled`（退回、停止、PR 关闭）。宿主把它写到卡片上（同 11.3 的写回）；卡片已不归这个 bot 时回 `-32602`，引擎不再重发。

组织的 bot（`bots.list` 里 `org: true`，id 为 `org:<id>`，含编码 bot 的组织实例 `org:code`）同样一个引擎一个文件夹，文件夹在 `bot-org/bots/<id>/`；它们没有 `cards`（不给个人的 bot 派卡）、不在个人的工作区里起任务。

`bots.list` 里带 `executors`（bot.json 的 `hands.executors`，运行时 kind，按字面匹配，`codex` 与 `codex-native` 是两个）的 bot：宿主给它引擎的 `executors` 只剩单子里本机就绪的，按单子的顺序；`task.launch` 点名单子外的执行者，宿主拒绝并说可选哪些；没点名的，用单子里第一个就绪的，一个都没就绪就拒绝并说明（编码卡片的任务没点名时交给 Alcove 在卡片的设备上选）。没有这个字段（旧版 Alcove）或为空，照旧给本机全部就绪的运行时。

### 11.6 `workspace.list`、`workspace.create`（请求，引擎 → 宿主，能力 `workspaces`）

用户的项目（Alcove 工作区），卡片的任务在其中运行。宿主只对个人 Index 声明 `workspaces`；声明了才有主 Session 工具 `workspace_list {}` 和 `workspace_create { dir, name? }`。`workspace.list` 参数 `{}`，结果是 `{ id, name, dir, profile }[]`，只列个人工作区。`workspace.create` 参数 `{ dir, name? }`：`dir` 是绝对路径或 `~/` 开头，必须在用户主目录下，不存在时宿主新建；已经是工作区的文件夹直接返回那个工作区。结果 `{ id, name, dir, profile }`。宿主拒绝时回 `-32602`，消息写明原因，工具原样交给模型。

### 11.8 Bot 之间派活（T19）

群里的 Bot 能把手上卡片的活派给同伴。Alcove 侧的约定（`cards.create` 的 `for` / `blocks`、派活的 Bot 自动成为新卡片的验收人、群外/绕圈/群暂停/到上限回 `-32602`）由宿主实现；这一节是引擎、边车这一侧的行为。

**工具。** `card_create` 多两个参数，**只在握手 `rooms` 非空时出现在 schema 里**（主 Session 的工具在每次列出时现算：Index 管理会话每次 `tools.list`、dsh 会话在装饰时；所以后来进群的 bot 要等下次列出或引擎重启，`rooms.changed` 会叫宿主重新列）。没有 `rooms`（旧宿主、个人 Index）时 schema 和以前一模一样，带了这两个字段的调用像任何未知字段一样被拒；schema 是旧的（列出时还有 rooms）而现在没有时，`execute` 拒绝 `for_card` 而不是透传。`for_card` 可以是卡片 id，也可以是候选的 `trigger_id`（`card-<id>`，11.3），工具把它规范成卡片 id 再交给宿主。同时带 `parent` / `workspace` / `needs` 时工具直接给错，不问宿主；`wait` 没有 `for_card` 也给错。宿主的 `-32602`（群暂停、群外、绕圈、到上限…）原样交给模型。工具的返回：`{ card_id, state, reused?, for_card?, waiting? }`。

**主 Session 的提示**（`## Rooms`，只在 `rooms` 非空且有 `cards` 时）：群、目标、能派给谁（同伴名字加 id，名字取自 `contacts`），以及规矩：只派自己做不了的那部分；写清做到什么算完；需要对方成果才能继续就 `wait: true`；对方的结果是宿主的通知（h-），不是主人的话；不要把对方派给你的活再派回去；群外的事找 Index；群暂停时说明现在不能派。验收的规矩（亲自看成品、最多退两次、拿不准就 ask）在 `## Cards` 一节，对所有卡片一样。

**`card.create` 返回后主 Session 和 Ticket 的状态怎么走**（结论）：

```
主 Session 收到卡片 A 的候选 (Trigger card-A, human:true)
  ├─ card_create { for_card: A, wait: true, assignee: Y }
  │    ├─ 宿主建 B（或复用），A 在 Alcove 里变成等待；派活的 Bot 是 B 的验收人
  │    └─ 引擎记一笔委派 { card: B, title, waiting: true }
  │         ├─ A 还没有 Ticket：暂存在卡片线程 chat/card:A 的 meta.delegations
  │         └─ A 已有 Ticket T：直接记在 T.delegations
  └─ orchestrator_route accept A → Ticket T（create 时把线程上的暂存搬到 T.delegations）

T 等待委派期间（delegations 里有 waiting && !done）：
  - ticket.changed 的 state 固定为 waiting，不带 question（从 T 一创建就是；带了会被宿主当成在等主人回答）
  - worker 报 ready：报告记在 Assignment 上，但 T 不结束，也不 relay 给主 Session（否则主 Session 会把没做完的
    成果当 result 发给主人）；Assignment 保持 running，worker 的会话一轮结束就空闲，不占执行者
  - 没有新的 Eval 在等它，所以没有评估超时；宿主 idle 退出引擎也不影响（状态在 SQLite）
  - worker 报 progress / blocked / failed 照旧

B 做完 → Alcove onCardCheck { bot: X, cardId: B } → 主 Session card_check（11.7，不变）
B 结束 → Alcove onCardAnswer { cardId: A, id: "h-B", text: 宿主写的说明 }
  → 边车：Trigger card-<A>-a-<id>，human:false，actor { source: "card", id: A }，meta { card: A, answer: id, cardResult: true }
    （和主人的回答同一个 id 规则、同一张卡片的线程；去重 key card-answer:<A>:<id>，重启后仍在）
  → 引擎 Intake：只交给订阅 chat/card:A 的活着的 Ticket（正在跑 → task.input 给 worker；ready 后在等 → 唤醒同一
    个 Assignment 再跑一轮；blocked 等人 → 不像别的自动消息那样被 hold）。有 Ticket 接收时**不进 Eval**。
    没有活着的 Ticket 接收（A 还没开 Ticket、已结束或被叫停）→ 进 Eval，gate 放行为推断候选（像 cardCheck 那样，
    外部 Source 伪造不了），主 Session 看到后自己决定；它**不是授权**，不唤醒任何已结束的 Ticket
  → 引擎把 T 里那张卡片的委派标为 done（按 answer id 认；别的还在等的不受影响）
  → worker 下一轮报 ready：没有等待中的委派了 → T 正常结束，卡片报 done

wait=false：不记 waiting（T 照常结束），h- 照样到达（T 还活着就是一条 Input；已结束就是主 Session 的候选）。
同一 id 重发：引擎 source.deliver 按 Trigger id 去重（duplicate），worker 不会收到两次。
```

**为什么不让 worker 自己等**：本地任务的会话一轮结束就报 ready，dsh 的 worker 空闲时也不占槽；让 worker 用 sleep 等会占着执行者（主 Session 的守卫也拒绝 sleep）。所以等待记在引擎的 Ticket 上，worker 一轮结束就放手，结果来了再跑一轮。

**边界**：T 被 split 时委派留在父票上，子票的 ready 不受影响（父票由子票确定性结算）；一张卡片派了几个 wait 的活，`h-<卡片 id>`（重试过的卡片是 `h-<卡片 id>-<次数>`）只解除对那一张的等待，全部结束后 ready 才算完成。

## 12. 增补（ADR 0010 I3：主会话对话优先）

`host.hello` 结果加可选字段 `conversation: boolean`。个人 Alcove 宿主（`daily` 边车没有接组织 bot 时）给 `true`；组织的 bot、Cloister bot 宿主和老宿主不给，行为不变。

给了 `true` 时，引擎把「本人说的话」当对话交给主 Session，而不是候选卡片。本人说的话指：`human` 为真、不是按钮动作（没有 `meta.action`）、带 `channel`，Source 是 `chat`、`lark`、`qq`、`wechat` 之一，并且要么是 `owner`（Source 与 `owner.source` 相同时只认 `owner.id`），要么来自 `trustedSources`。这类 Trigger：

- 不再按线程订阅转给进行中的 Ticket，一律交 Eval；Eval 的候选只含这类 Trigger 且为显式请求时，主 Session 收到的是带标题行的原话（`[飞书 · 12-07 21:03 · trigger_id lark-om_1]` 加正文），Eval 随即记为 `ignore`（原因码 `conversation`）。主 Session 之后要为它开任务、挂到 Ticket、记提醒，仍用原来的工具和这个 `trigger_id`。
- 主 Session 这一轮结束时，最后一段回答经 Outbox 以 `reply` 发回这条消息的 `channel`（消息 id `conversation-answer` 加 Trigger id 的散列）。一轮里收到几个会话的消息时，回答按单独成行的 `[飞书]`、`[Alcove]` 等标签分段，各回各的会话；没有标签的部分回最新那条消息的会话。一轮出错时回一句「这句没能答上」，被取消的不回。
- 主 Session 多四个工具：`read`（读文件，PNG/JPEG/GIF/WebP 当图片看）、`glob`（列目录、按名字找文件）、`grep`（搜文件内容）和 `subagent`。子 agent 继承主 Session 的工具表，所以也只能读文件、搜文件和搜网页，不能写文件、跑命令。要改文件、跑命令时主 Session 开任务（`orchestrator_route` accept）。这四个和 `skill`、`web_search`、`web_fetch` 一样总是给，不受 bot.json `tools` 白名单限制；白名单只管其余内置工具和插件工具。
- 引擎在主 Session 空闲且这些回答都发出（或等了两分钟以上没被任何一轮收进去）之后，`engine.idle` 才答 `quiescent`，`engine.settled` 才为真。

别人的消息、组织转来的回合、群聊和规则产生的 Trigger 照旧走候选卡片和路由协议。

## 13. 增补（ADR 0010 I4：记忆四层）

只增可选字段与可选方法，`dailyTools.hostProtocolVersion` 仍为 `1.4.0-draft`。老宿主忽略新字段、不调新方法，行为不变。

**`agent.prompt`** 的 `agent` 加两个可选字段，宿主原样交给 Index 运行时的 `session/prompt`：

| 字段 | 说明 |
| --- | --- |
| `context` | 主 Session 每一步放在历史之后的运行时上下文：常记的记忆、和这条消息话题相关的记忆（合计约 2K token）、「今天」（今明两天的日程、过期和今天到期的待办，约 1K token）。引擎每次提交都重算；运行时不写进会话日志。整理会话不带。 |
| `compaction` | `{ style: "assistant" }`：主 Session 总会压缩，摘要按天写（ADR 0010 第 2.2 节）。整理会话不带。 |

**`memory.sync`** 的条目加 `pinned`（常记）、`scope`（`global` 或 `workspace:<id>`）、`by`（谁写的）。常记的全部发，其余最新的最多 5000 条（宿主页面只列最新的一部分，搜索和导出用全部）。

**`diary.sync`**（通知，引擎 → 宿主，声明 `memory` 时）参数 `{ days: { day, text?, messages }[] }`，最新的一天在前、最多 366 天：`text` 是主 Session 压缩检查点里那一天的摘要（`## 经过` 下的 `### MM-DD`），没有时只有 `messages`（往事索引里那天的消息条数）。握手后发一次，索引读到新检查点或忘掉一天后再发。

**`backfill.progress`**（通知，引擎 → 宿主，声明 `memory` 时）参数 `{ day?, done, total, state, at? }`：主 Session 的首次整理（ADR 0010 I5，老用户以前的历史按天回填摘要）进行到哪了。Index 运行时每整理一天写一个 `reason: "first-run"` 的检查点，`compaction/start`、`compaction/end` 带 `backfill`；引擎的往事索引读到就发，整理期间每 2 秒读一次日志。`state` 为 `running`（正在整理第 `done + 1` 天，共 `total` 天，`day` 是那一天）、`paused`（写摘要的模型一直失败，下次有对话时接着整理）、`done`（`total` 天都整理完了，每天的摘要已在 `diary.sync` 里）。握手后正在整理时再发一次。宿主在对话视图里显示一条随进度更新的状态（例如「正在整理以前的对话（第 3 / 41 天）」）。整理期间引擎对 `engine.idle` 回答稍后再问；15 分钟没有新进度就不再等。

**`memory.export`**（请求，宿主 → 引擎）无参数，结果 `{ export: { memories, days } }`：全部活着的记忆（常记在前，其余由新到旧）和全部日记天，不受 `memory.sync`、`diary.sync` 条数上限限制，供宿主「导出」写文件。

**`memory.edit`**（请求，宿主 → 引擎）参数 `{ id?, op?, label?, text?, pinned?, scope? }`，结果 `{ edited, memory? }`（`memory.id` 是写下的那条：改了字就是新 id，宿主据此改写仍在排队的同一条修改）。没有 `id` 是新加一条（要 `label`、`text`）；有 `id` 时，改了 `label` 或 `text` 就写一条新的、对旧的追加 `forget`（同整理的合并），只改 `pinned`、`scope` 就原地改。`id` 不是活着的记忆时 `edited: false`。新加和修改都可带宿主的 `op`（排队修改的稳定键）：引擎记下这个 `op` 最后写成的记忆，同一 `op` 再来（应答丢了重发，或排队中又改过）就改那一条，不再新加，也不会因为旧 id 已被取代而落空。记为 `host:owner` 写的，随后发 `memory.sync`。

**`history.forget`**（请求，宿主 → 引擎）参数 `{ day: "YYYY-MM-DD", at?, start?, end? }`（`day` 是本机日历日；`at` 是点「忘掉」的 ISO 时刻，宿主离线排队时带上，缺省为收到时；`start`/`end` 是宿主日历上这一天的起止 ISO 时刻，引擎按这段时间而不是自己的时区判断哪些消息和记忆属于这一天，缺省按引擎本机日历；Index 写的 `context/forget` 也带 `start`/`end`），结果 `{ forgotten: true, memories }`。「忘掉这一天」以 `at` 为界：那天在 `at` 之前写下的记忆全部 `forget`（`memories` 是条数）；往事索引删掉那天 `at` 之前的消息并记墓碑（`history_forgotten`），重建索引时照样跳过；日记删掉那一天；再以 `/forget <day>` 排队交给主 Session（引擎在随副本复制的 `forget_cut` 表里按会话记下这条提示的 messageId 和 `at`，索引或接管日志时，跟在它后面的 `context/forget` 仍以 `at` 为界，而不是这一轮跑的时刻），Index 运行时在会话日志追加 `context/forget { day, fromSeq, toSeq, at }`，把那天的消息从当前上下文换成一行说明（已按要求忘掉），摘要里有那一天时重写摘要（失败时机械删掉那一节），写出新的检查点；恢复会话时同样跳过。原始日志不删。随后发 `memory.sync`、`diary.sync`。

**`history.personal`**（请求，宿主 → 引擎）参数 `{ conversations: { id?, cut?, workspace, title, updatedAt, messages: { role, text }[] }[] }`，结果 `{ indexed }`。开了「也读个人工作区里的对话」时，宿主每天整理读到的个人工作区对话原样交给引擎，进往事索引（会话名 `personal:<工作区 id>/<任务 id>`，老 Alcove 没给 `id` 时用工作区名和标题；来源「个人工作区 <工作区>」）；同一段对话再读到时只加新消息，`cut`（只有后半段）时按和已收消息的重叠对齐，忘掉的那天不收。

主 Session 的工具：`memory_write` 加可选 `pinned`、`scope`、`supersedes`；`memory_read` 改为全文检索（三个字符以上的词走 FTS5 trigram，较短的词走子串匹配，多个词都要命中）；新增 `history_search { query, since?, until?, source?, limit? }` 和 `history_read { ref, around? }`（`history_read` 要的那条超过索引保存的 20000 字时从会话日志读全文）。整理会话多一个 `history_settled { since?, after?, limit? }`：滚动摘要「已定」里出现过的条目，不带 `after` 时从上一次正常结束的整理读到的地方接着读（引擎记下整理读到哪，作业失败或中断不推进），结果带 `next` 时还有，带 `after: next` 接着读；`memory_tidy` 加 `adds: { label, text }[]` 把其中长期有效的记成记忆，`memory.tidied` 的条目相应多一种 `kind: "add"`（宿主整理记录里可撤销）。主 Session 被接管来的新会话替换时，旧会话在往事索引里的行、它的检查点给的日记和「已定」一并删掉；dsh 运行时接手时，忘掉的那天的消息事件不转进它的会话；主 Session 读 `trigger/`、`thread/`、`triggers` 等资源时，忘掉的那天的消息只剩 id 和时间、不给原文。往事索引是引擎库里的派生数据（`history`、`history_fts`、`history_cursor`、`history_forgotten`、`diary`），不进变更流复制；主 Session 每次空闲时增量读日志。

## 14. 增补（ADR 0016：每次执行一个 id、决策闸、整合负责人）

本节是 [ADR 0016](https://github.com/yiyiSmallti/precinct-charter/blob/main/docs/adr/0016-attempts-and-decision-gates.md) 对本协议的增补，`dailyTools.hostProtocolVersion` 为 `1.5.0-draft`，`protocol` 仍为 `daily-tools-host/1`。同第 9 节，只增可选字段与可选方法，不给时行为不变。

### 14.1 每次执行

- Assignment 加 `attempt`（从 1 起）与 `retryOf`（它替换的上一次的 Assignment id）。旧数据没有这两个字段，读的一方按数组位置推出 `attempt`。
- `task.launch` 加可选 `attempt`、`retryOf`，供宿主显示，宿主也可据 `retryOf` 接着用被中断的会话（见 `task.launch`）；`taskId` 照旧等于 Assignment id。
- 宿主的 `task.update` 若是这张未结束 Ticket 上某次已被替换的执行发来的，引擎照旧不采纳，但在 Ticket 的 `staleReports` 里记一条（`via: "host"`），并发 `ticket.changed`。
- 进程内 worker 的 `orchestrator_report` 加 `assignment_id`（引擎在每条派活消息里给出）。名字不是当前这次执行的回报被拒（错误 `staleAssignment`），同样记进 `staleReports`（`via: "worker"`）。不带 `assignment_id` 的旧 worker 照旧按当前执行处理。
- `ticket.changed` 加可选 `attempts[]`：`{ id, attempt, retryOf?, state, executor?, startedAt?, endedAt?, endedReason?, report?: { state, summary, at } }`。被人停掉的 Ticket 上那次执行没有自己的结束原因，投影写 `cancelled`。

### 14.2 决策闸

- Ticket 加 `gates[]`：`{ id, question, options[], askedBy, state: open | answered | withdrawn, at, answer?, answeredBy?, answeredAt? }`。worker 用工具 `orchestrator_ask { assignment_id, question, options }`（2–4 个选项）开闸，立即返回闸 id；宿主声明了 `tickets`，或 `primary` 为 `cloud` 时才有这个工具。
- 有未答的闸时：`retry` 被拒（`gateOpen`），换执行者只记下不派发，排队的 Assignment 不派发；worker 自己可以接着做不依赖答案的部分。Ticket 结束时未答的闸变为 `withdrawn`。
- **`gate.answer`**（请求，宿主 → 引擎）`{ ticketId, gateId, answer, by }`。第一个答复生效，作为一条输入交给当前那次执行（不是开闸那次时注明是第几次问的），回 `{ accepted: true }`；之后相同的答复回 `{ accepted: true, duplicate: true }`，不同的回 `{ accepted: false, reason: "answerConflict", conflict: { answer, by, at } }`；不是选项之一回 `notAnOption`，已撤回回 `gateWithdrawn`。只能由宿主按人的点击发出。
- `ticket.changed` 加可选 `gates[]`（附 `attempt`）；有未答的闸时 `state` 为 `waiting`。`daily` 边车把第一个未答闸的选项（2–4 个，每个至多 20 字）画成面板按钮 `gate-<闸 id 前 8 位>-<选项序号>`（Alcove 的按钮 id 只许小写字母、数字、`_`、`-`），点击转成 `gate.answer`；其余未答闸写在 `detail` 里，前一个答完才有按钮。`detail` 还写执行记录；`attempts`、`gates` 也原样随 `tasks.upsert` 交给 Alcove，供其他设备显示。
- 主力在云端时引擎写 Outbox 卡片，messageId `gate:<闸 id>`（24 小时未答重发，`gate:<闸 id>:<时间>`），`meta.gate` 为闸 id，每个选项一个 `confirm` 按钮，另有 `later`；`action.settled` 落到 `gate.answer`，`by` 为 `cloud`。
- 开工确认仍是第 9.5 节的 `awaitingStart`：它随复制进 Cloister，改形状会破坏那边的契约，所以没有改成闸。

### 14.3 整合负责人

- `orchestrator_ticket_split` 加可选 `integrator`：`parent` 或 `person`。两个以上子 Ticket 各有自己的 worktree（有 `worktree_name`、没有 `after`）时必须给，否则报 `integratorRequired`；用 `after` 接着前一个 worktree 的不算。
- `parent`：全部子 Ticket 结束且无失败时，父 Ticket 起一次整合 Assignment（照常 `task.launch`），输入里列出各子 Ticket 的 worktree、交付物和报告；它的报告与交付物结算父 Ticket。整合失败可以重试。
- `person`：照第 9.3 节确定性汇总，摘要末尾写明由本人整合。
- 子 Ticket 的任务说明随之改为「整合负责人负责合并与 Issue 评审」（`parent` 时还要求只报分支、不开 PR）。

### 14.4 diff 上的评论（ADR 0018 决定 4）

`plan.update` 增加 `change`：`{ kind: "review", text }`。人在 Alcove 的 diff 查看器里对这张 Ticket 的改动写的评论，合成一条消息，引擎作为输入交给当前那次执行；拆分后还没开始整合的父 Ticket 回 `applied: false`。`daily` 边车把 Alcove 的 `onTaskEdit{ review }` 转成它。

**`project.capability`**（请求，引擎 → 宿主，能力 `cloister.capabilities`）组织成员 Index 调用固定连廊能力，不接受任意 URL、方法或成员身份。参数 `{ operation, arguments?, trigger_id }`。先调用 `catalog` 获取白名单。查询沿用原项目权限；写请求必须携带本人当前 Alcove 对话的请求 ID，只返回待确认链接。受理的浏览器以本人会话并按原业务接口执行。设备、Gitea 与管理员专用动作保留对应入口。
