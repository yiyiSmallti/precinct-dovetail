# D8 每次执行一个 id、决策闸、整合负责人 e2e 报告（ADR 0016）

引擎层用 `e2e/d8-attempts-gates.spec.ts`（核心 harness，`pnpm vitest run --config e2e/d8.config.ts`，`D8_REPORT=<文件>` 输出证据 JSON）；运行时层用 `tests/runtime.spec.ts` 里的两个 ADR 0016 用例（真工具调用）；边车层用 `plugins/alcove/daily/sidecar/panel_test.go` 的 `TestPanelWire`（真 sidecar + 脚本化 Alcove + conformance 假引擎）。

| ADR 验收 | 步骤 | 结果 | 位置 |
|---|---|---|---|
| 1 | 重试后新执行还没开始，旧执行晚到的 `ready` 被拒（`staleAssignment`），Ticket 不结束，`staleReports` 记一条；第 2 次的 `ready` 结掉 Ticket | PASS | d8 决定 1；runtime.spec「refuses, and records…」 |
| 2 | 一次重试、一次改派、一次停止：投影出 3 次执行，结束原因 retried / reassigned / cancelled，`retryOf` 串起来 | PASS | d8 决定 1 |
| 3 | worker 开闸，Ticket 进 `waiting`；闸未答时重试被拒；iPhone 先答生效，同答为重复，MacBook 不同答复得到冲突与先答者；答复送到 worker | PASS | d8 决定 2；runtime.spec「holds a ticket…」 |
| 3 | 闸未答时换执行者只记下，答复后才派发，输入注明是第几次问的；Ticket 结束撤回闸 | PASS | d8 决定 2 |
| 3 | 面板行带闸选项按钮（`gate-<闸 id 前 8 位>-0`）与「等你决定」「第 1 次 · 已重试」说明；点按钮经 `gate.answer` 到引擎，第二个不同答复回「已被 iPhone 答复」 | PASS | TestPanelWire 4b |
| 4 | 开工确认行为不变（沿用 `awaitingStart`，见 HOST-INTERFACE 13.2 末条） | PASS | d7-three-tier.spec.ts |
| 5 | 两个各有 worktree 的子 Ticket 不写整合负责人被拒；`after` 串起来的不需要；`parent` 整合：两子 ready 后父 Ticket 起整合执行，其交付物结算父 Ticket；`person`：父 Ticket 立即结算并写明 | PASS | d8 决定 3 |

## 与 ADR 草稿的出入

- 没有改成每次执行一个会话（`worker-<ticketId>-<attempt>`）：执行器设计上让后来的执行沿用同一个会话的上下文，改会话 id 牵动会话存储与 20 余处调用。改为每条派活消息带 `assignment_id`、回报带它并严格匹配，旧回合的回报一样被拒。
- 「待确认」没有换成 `start` 闸，原因见 HOST-INTERFACE 13.2。
- 整合负责人只支持 `parent`、`person`；「由某个子 Ticket 最后一个做并合并」需要一张子 Ticket 等多个兄弟，现有 `after` 只能等一个，未做。
- 闸的选项必填：面板与云端卡片都只有按钮，没有自由输入。
