# 不变量清单：dovetail-daily-tools（bundles/daily-tools）

分支 `inv-E`。所有路径相对 `bundles/daily-tools/`，证明在 `invariants/proofs/dovetail-daily-tools/`。

## 运行命令

在 `bundles/daily-tools/` 下运行：

| 内容 | 命令 | 预期 |
|---|---|---|
| 不变量测试（应全绿） | `npx vitest run --config vitest.invariants.config.ts` | 4 个文件通过；T-4、T-6 已直接断言在 Ticket 随机测试里 |
| 加大随机次数 | `INVARIANT_RUNS=2000 npx vitest run --config vitest.invariants.config.ts` | 通过 |
| 转正后的反例测试 | `npx vitest run tests/invariants` 或 `pnpm test` | `tests/invariants/*.invariant-fixed.spec.ts` 4 个文件全部通过 |
| 反例（预期失败） | `INVARIANTS_CEX=1 npx vitest run --config vitest.invariants.config.ts` | 本清单的 13 个反例用例都已修复并转正，cex 文件已删除；cex 模式设了 passWithNoTests，此命令现在没有测试可跑、直接通过 |
| TLA+ 模型 | `cd invariants/proofs/dovetail-daily-tools && ./run-tlc.sh TicketSplit TypeOK EndedQuiet GateHolds SplitNoWorker NotStuck AfterRespected ChildImpliesParent` | 4 条成立，3 条违反（模型描述的是修复前的代码，见 RUN.md） |

普通 `pnpm test` 用的是 `vitest.config.ts`，只收 `tests/**/*.spec.ts`。属性测试 `tests/invariants/*.invariant.test.ts` 不进 CI；
修好的反例用例转正到 `tests/invariants/*.invariant-fixed.spec.ts`，会被 `pnpm test`（CI 的 `pnpm check`）收进去。
`pnpm typecheck` 包含全部测试文件，也通过。
所有转正的用例都是确定性的。CEX-S-3 是计时断言：要求 200ms 内算完，修复后与 INTERVAL 无关、不到 1ms。

状态取值：**已证明**（穷举或忠实形式化）／**有反例**／**已修复（反例测试转正）**／**仅测试未证伪**／**未处理**。
用 TLC 穷举的是一个有界的抽象模型。凡是只在模型里成立的不变量，状态都写成真实代码上的状态，并单独注明「模型内成立」。

---

## 一、日程与提醒（src/app/daily.ts）

测试文件：`tests/invariants/schedule.invariant.test.ts`。反例（已转正）：`tests/invariants/schedule.invariant-fixed.spec.ts`。
参照实现：`tests/invariants/schedule-reference.ts`。它不复用被测代码的推算逻辑，而是按本地日历逐日枚举，再用 Intl 反解出时刻，覆盖 20 个时区，包括 Lord_Howe（半小时 DST）、Chatham、Santiago、Asuncion、Casablanca、Gaza、Troll 和 Dublin（负 DST）。

| 编号 | 陈述 | 出处 | 方法 | 状态 | 证据 | 反例摘要 |
|---|---|---|---|---|---|---|
| S-1 | `nextOccurrence` 严格单调：下一次总是晚于上一次 | daily.ts:227 | fast-check，随机规则、时区、起点 | 仅测试未证伪 | `S-1` 用例 | — |
| S-2 | 前 12 次发生时刻与逐日枚举的参照一致（跨 DST、月末、31 日跳月、闰年） | daily.ts:227-262 | fast-check 对照参照实现（1500 次通过） | 仅测试未证伪 | `S-2` | 测试里的时区不含 Apia；整天被跳过的情况见 S-13 |
| S-3 | `COUNT=n` 恰好产生 n 次（包括第一次） | daily.ts:230 | fast-check | 仅测试未证伪 | `S-3` | — |
| S-4 | 带 `Z` 的 UNTIL：最后一次不晚于 UNTIL，且不漏掉 UNTIL 之前的任何一次 | daily.ts:188-193, 259 | fast-check | 仅测试未证伪 | `S-4` | — |
| S-5 | `parseRule` 往返一致、大小写与 `RRULE:` 前缀无关；不支持的部分、0、负数、非整数都被拒绝 | daily.ts:167-201 | fast-check | 仅测试未证伪 | `S-5` | 附带观察：`INTERVAL=0x10` 被当成 16 接受（Number() 宽松），属于低风险的宽松解析 |
| S-6 | `schedule.fired` 按 (id, at) 幂等：重放、乱序、旧 at 都不会让日程多走一步 | daily.ts:502-517，HOST-INTERFACE.md | fast-check，真实 Daily 加内存 SQLite | 仅测试未证伪 | `S-6` | — |
| S-7 | create/cancel/fired 并发进行、宿主随机失败之后，本地 schedule 表等于「只按成功请求更新」的宿主副本 | daily.ts:475-517（serial 队列） | fast-check，随机失败并重放失败的 fired | 仅测试未证伪 | `S-7` | 对已有 id 的 create 例外，见 S-15 |
| S-8 | 外发 Schedule 不带 `fired` | daily.ts:162 | 断言 | 仅测试未证伪 | `S-8` | — |
| S-9 | 每次发生的本地钟点等于第一次的钟点；只有落在被跳过的时间上时才后移，后移量不超过 DST 差（≤2h） | daily.ts:233-235, 213-220 | fast-check | 仅测试未证伪 | `S-9` | — |
| S-10 | 只写日期的 UNTIL（如 `20261231`）指日程时区里的那一天，包括当天 | daily.ts:190-191 | 定向用例 | 已修复（反例测试转正） | `tests/invariants/schedule.invariant-fixed.spec.ts` CEX-S-1 | 截止点按 UTC 的 23:59:59 算：洛杉矶漏掉 12-31 那次，奥克兰多出 2027-01-01 那次 |
| S-11 | 一个能建成功的日程，到点 fired 之后总能前进或结束，不会卡住 | daily.ts:176-177, 243-245 | 定向用例 | 已修复（反例测试转正） | `tests/invariants/schedule.invariant-fixed.spec.ts` CEX-S-2 与补充用例 | INTERVAL 没有上界：`FREQ=DAILY;INTERVAL=100000000` 建成功后，每次 fired 都抛 `RangeError: Invalid time value` |
| S-12 | 计算下一次的时间与 INTERVAL 无关（有界） | daily.ts:241-251 | 计时用例 | 已修复（反例测试转正） | `tests/invariants/schedule.invariant-fixed.spec.ts` CEX-S-3 与补充用例 | WEEKLY 要循环 7×INTERVAL 次；INTERVAL=1e6 约 1.6s，在 firedNow 的事务里同步阻塞事件循环 |
| S-13 | DAILY 的 INTERVAL 节拍从第一次算起，不受整天被跳过影响 | daily.ts:238-240 | 定向用例对照参照 | 已修复（反例测试转正） | `tests/invariants/schedule.invariant-fixed.spec.ts` CEX-S-4 | Pacific/Apia 2011-12-30 整天被跳过，隔天提醒从此永久错开一天（1-2、1-4… 应为 1-1、1-3…） |
| S-14 | 发给宿主的 Schedule（`schedule.set`、`schedule_list`）只含协议字段 | daily.ts:162，HOST-INTERFACE.md Schedule | 定向用例 | 已修复（反例测试转正） | `tests/invariants/schedule.invariant-fixed.spec.ts` CEX-S-5 与补充用例 | `wire()` 只去掉了 `fired`，引擎自己记的 `start` 也外发出去了 |
| S-15 | create 失败的回滚不会丢掉已有的同 id 日程 | daily.ts:476-486 | 定向用例 | 已修复（反例测试转正） | `tests/invariants/schedule.invariant-fixed.spec.ts` CEX-S-6 | 回滚做的是 `deleteSchedule(id)`，把原来那条也删掉了；宿主那边仍有原来那条。当前调用方总用新 id，所以走不到 |

## 二、Ticket／Assignment 状态机（src/core/tickets.ts、assignments.ts）

随机测试：`tests/invariants/tickets.invariant.test.ts`。真实 Engine 加内存仓库，每个序列最多 40 步，操作包括 accept、split、launch、deliver、report、stop、plan、retry、message、interrupted；跑过 5000 次。
反例（已转正）：`tests/invariants/tickets.invariant-fixed.spec.ts`。模型：`invariants/proofs/dovetail-daily-tools/TicketSplit.tla`。

| 编号 | 陈述 | 出处 | 方法 | 状态 | 证据 | 反例摘要 |
|---|---|---|---|---|---|---|
| T-1 | 已结束的 Ticket：所有 Assignment 都已结束，没有 attention | tickets.ts:652-676, 700 | TLC（EndedQuiet，模型内成立）加 fast-check | 仅测试未证伪 | `T-1/2/3/5/8/9` 用例；RUN.md | — |
| T-2 | 等开工确认（awaitingStart）的 Ticket 不跑、也不排 launch | tickets.ts:62, 315 | TLC（GateHolds，模型内成立）加 fast-check | 仅测试未证伪 | 同上 | — |
| T-3 | 已拆分的父 Ticket 没有自己在跑或排着的 worker | tickets.ts:274 | TLC（SplitNoWorker，模型内成立）加 fast-check | 仅测试未证伪 | 同上 | — |
| T-4 | 带 `after` 的子 Ticket 在跑或排 launch 时，它依赖的兄弟已结束（两者共用一个 worktree，不能同时有 worker） | tickets.ts:539（wake）, 456-495, 571 | TLC 找到反例，再在真实 Engine 上复现 | 已修复（反例测试转正） | `tests/invariants/tickets.invariant-fixed.spec.ts` CEX-T-1；随机测试 `tickets.invariant.test.ts` 也断言 | A 完成、B 在 A 的 worktree 里跑；人的追问附到 A，A 被 wake，于是 A、B 同时在跑 |
| T-5 | 每个 Ticket 至多一个未结束的 Assignment，而且是最新的那个 | assignments.ts:37-130 | fast-check | 仅测试未证伪 | 同上 | — |
| T-6 | 子 Ticket 还在进行（live）时，父 Ticket 也在进行；子 Ticket 的新结果会反映到父 Ticket 的结算里 | tickets.ts:456-495, 539 | TLC 找到反例，再在真实 Engine 上复现 | 已修复（反例测试转正） | `tests/invariants/tickets.invariant-fixed.spec.ts` CEX-T-2；随机测试 `tickets.invariant.test.ts` 也断言 | 两个子 Ticket 都完成后父 Ticket 按 completed 结束；之后人的消息唤醒 A，父 Ticket 仍是 ended；A 再报 failed 也不会重新结算父 Ticket |
| T-7 | 模型类型不变量 TypeOK | TicketSplit.tla | TLC 穷举 1147 个状态 | 已证明（仅对抽象模型） | RUN.md | — |
| T-8 | Input 的 id 唯一；undelivered ⊆ inputs | tickets.ts:521-532 | fast-check | 仅测试未证伪 | 同上 | — |
| T-9 | 不卡死：live、未拆分、最新 Assignment 是 pending 但没排 launch 的 Ticket，必然在等开工、等人、等依赖，或者刚 launch 失败等人回话；人一回话就会重新排 launch | tickets.ts:521-532（`!ticket.after` 在 :531） | TLC（NotStuck，加上 MessageLive 动作后违反），再在真实 Engine 上复现；没有 after 的部分用 fast-check | 已修复（反例测试转正） | `tests/invariants/tickets.invariant-fixed.spec.ts` CEX-T-3 | 带 after 的子 Ticket 在依赖已结束后 launch 失败，人回话时不会像普通 Ticket 那样重新 launch，因为条件写的是 `!ticket.after`，不是「after 已满足」 |

## 三、Effects 队列与交接（src/app/effects.ts、replica.ts、runtime.ts）

反例（已转正）：`tests/invariants/effects.invariant-fixed.spec.ts`。用真实的 Store、Replica 和 Effects 搭两个引擎，走复制流。

| 编号 | 陈述 | 出处 | 方法 | 状态 | 证据 | 反例摘要 |
|---|---|---|---|---|---|---|
| E-1 | 有序种类（`relay`、`notice`）按入队先后送达主 Session，换到另一处运行（replica.apply）之后也是如此 | effects.ts:64, 70, 117-118；replica.ts:17；runtime.ts:359-365 | 两个真实引擎之间走复制流复现 | 已修复（反例测试转正） | `tests/invariants/effects.invariant-fixed.spec.ts` CEX-E-1、CEX-E-1b | Effects 的 seq 只在构造时取 MAX(seq)，effect 行连同 seq 一起被复制过来；接手的引擎新排的行 seq 更小，于是先送达。notice 在正常交接路径上就会遇到，因为 quiesce 只检查 relay |
| Q-1 | quiesce 答 quiescent 时，没有在跑的模型回合、没有排着的 relay、没有待评估的线程；检查和设置 closingFlag 之间没有 await | runtime.ts:487-498 | 代码审查（检查是同步的） | 未处理（只做了审查，没写测试） | — | 审查结论：成立。但检查项里没有 notice、launch、delivery，见 E-1。2026-12-18 起：在跑或 5 秒内到期的 Effect（Outbox 的回复除外）也让它答 `quiescent: false`；晚些才到期的给宿主留 `effects-wake` 唤醒（存唤醒要 await，所以之后再查一遍 5 秒内到期的，才设 closingFlag），见 `bundles/daily-tools/e2e/c-idle-wake.spec.ts` |

## 四、记忆、待办（src/app/daily.ts DailyStore）

测试：`tests/invariants/memory.invariant.test.ts`。反例（已转正）：`tests/invariants/memory.invariant-fixed.spec.ts`。

| 编号 | 陈述 | 出处 | 方法 | 状态 | 证据 | 反例摘要 |
|---|---|---|---|---|---|---|
| M-1 | 活记忆集合 = (人写的 ∪ 所有合并产物) − 人忘掉的 − 仍生效的 tidy 的输入 − 已撤销的 tidy 的输出。任意 remember、forget、tidy、untidy 交错都成立，包括「撤销一个其产物已被后来的 tidy 合并的 tidy」 | daily.ts:49-116 | fast-check 对照集合模型（2000 次通过） | 仅测试未证伪 | `M-1/M-2` | — |
| M-2 | `memories()` 里 id 唯一；tidy 引用了不活的 id 时整体不变 | daily.ts:40-45（id UNIQUE）, 78-87 | 同上 | 仅测试未证伪 | 同上 | — |
| M-3 | 宿主重发同一个 `todo.add`（同一 id）时返回第一条，不重复建 | daily.ts:446-455，todo 表 PRIMARY KEY | 定向用例 | 仅测试未证伪 | `M-3` | — |
| M-4 | `untidy` 幂等：第二次答 false，不写表 | daily.ts:101-116 | 定向用例 | 已修复（反例测试转正） | `tests/invariants/memory.invariant-fixed.spec.ts` CEX-M-1 | 第二次撤销同一个合并仍答 true，并再插入一条 `untidy:` forget 行；每次重发都会让表多一行 |

## 五、改设置要人确认（src/app/confirmations.ts、settings.ts、prompts.ts）

测试：`tests/invariants/confirmations.invariant.test.ts`。

| 编号 | 陈述 | 出处 | 方法 | 状态 | 证据 | 反例摘要 |
|---|---|---|---|---|---|---|
| C-1 | `src/` 里写设置和提示词的调用点只有 Confirmations.settled（origin `confirmed`）和来源同步（`sync`）。没有以 `tool` 或 `panel` 直接保存的路径；`saveSettings` 只在 settings.ts 里调用 | confirmations.ts:117-120；settings.ts:286；runtime.ts:179；tools/main.ts:371-415 | 静态审计（正则扫描全部 src/*.ts） | 仅测试未证伪 | `C-1` | — 审计是文本层面的，经别名调用会漏掉，所以不算证明 |
| C-2 | 只有对一条 pending、未过期（24h）提议点了 confirm 才会保存；保存的正是提议里记下的改动，origin 是 `confirmed`，每条提议至多保存一次；伪造的 messageId、按钮与 kind 不一致、later、重放都不会保存；同一次点击重放得到同样的 applied | confirmations.ts:71-130 | fast-check，真实 Confirmations 加假 Settings（3000 次通过），时间、外部修改、伪造点击随机交错 | 仅测试未证伪 | `C-2` | — |

审查结论（没有单独列为不变量）：`orchestrator_policy_sync`（tools/main.ts:393）不经确认，从 Source 刷新成员。它只写 `policy.sources[id]`（settings.ts:286，origin `sync`），与设置页的同步按钮等价，判断为设计如此，不算绕过。
