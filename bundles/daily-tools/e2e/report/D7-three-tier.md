# D7 three-tier e2e 报告

ADR 0008 四层验收。引擎层用 vitest 核心 harness 与宿主夹具;边车层用真 sidecar 二进制 + 脚本化 Alcove + conformance 假引擎。

| 节 | 步骤 | 结果 | 位置 |
|---|---|---|---|
| 1 | accept 带 executor/worktree;project dispatch 停在 awaiting_start,不派发 | PASS | d7-three-tier.spec.ts |
| 1 | 个人请求不经开工确认,立即派发 | PASS | d7-three-tier.spec.ts |
| 1 | plan.update start 解除闸门并派发;return 结束并写 ignore 决策 | PASS | d7-three-tier.spec.ts |
| 1 | split 建 2–8 子单;after 依赖挂住;父单确定性结算(聚合 executors/summary) | PASS | d7-three-tier.spec.ts |
| 1 | 子单失败 ⇒ 父单 failed;取消的子单排除在聚合外 | PASS | d7-three-tier.spec.ts |
| 1 | 运行中子单改执行者:停 Assignment 并以新执行者重拉 | PASS | d7-three-tier.spec.ts |
| 1 | order 调整不得破坏 after 依赖 | PASS | d7-three-tier.spec.ts |
| 1b | retry 在 awaiting_start 票上拒绝,无 task.launch | PASS | d7-three-tier.spec.ts |
| 1b | retry 在 split 父单上拒绝,父单不再有自己的 Worker | PASS | d7-three-tier.spec.ts |
| 1b | awaiting 子单改执行者只记录不派发;start 后按新执行者拉起 | PASS | d7-three-tier.spec.ts |
| 2 | ticket.changed 投影:queued/running/cancelled 映射(F-4),workspace 由宿主补(F-5) | PASS | d7-three-tier.spec.ts |
| 3 | 无能力时 project_read/knowledge_write/notify 已注册但回报缺失能力错误 | PASS | d7-total-bot.spec.ts |
| 3 | 有能力时 project_read/knowledge_write/notify 按 9.6 形状走 wire;主会话无 dispatch 工具 | PASS | d7-total-bot.spec.ts |
| 3 | knowledge_write 的 sources("会话#起-止[@提议]")按 ADR 0013 S4 转成 {session, from_seq, to_seq, suggestion?} 交宿主(2026-12-08) | PASS | d7-total-bot.spec.ts |
| 3 | schedule Trigger human:false 被收下(不过滤) | PASS | d7-total-bot.spec.ts |
| 4 | host.hello 带 executors(id=kind/label=title/mode,只有 ready)与 primary device | PASS | sidecar/panel_test.go TestPanelWire |
| 4 | ticket.changed awaiting_start → tasks.upsert 带 开工/退回;done 票的 deliverable 映射 files | PASS | TestPanelWire |
| 4 | onTaskEdit action=start → plan.update 到引擎;拒绝时 applied:false 与原因原样传回 | PASS | TestPanelWire |
| 4 | task.launch 带 executor/worktree → task.start 同名字段;reuseOf 由票号翻译成首个任务 id | PASS | TestPanelWire |
| 4 | onProvidersChanged → executors.changed 到引擎;localEnabled false 清空清单 | PASS | TestPanelWire |
| 4 | 引擎重启重握手后未终结票重发到面板 | PASS | TestPanelRestartRepush |

## 说明

- 第 3 节修正了实现:org 工具原先按注册时能力门控,但主 Session 在 host.hello 之前装饰,工具永远不会出现;改为始终注册、执行时检查能力并返回缺失错误(决定 7 的"tool error"语义)。
- 第 4 节在 plugins/alcove/daily/sidecar/panel_test.go,假 Alcove 增加了 runtime.providers/tasks.upsert/task.start 等桩;conformance 假引擎增加 ticket/taskx 规则与握手后未终结票重发。
- 早先这轮 e2e 还暴露并修复了 tickets.ts 的两处泄漏:retry/wake 绕过开工闸门与 split/restart 在 awaitingStart 时派发。
