# dovetail-daily-tools 证明与模型检查的运行说明

## TicketSplit.tla（Ticket／子 Ticket 生命周期，TLC）

模型对象：父 Ticket P 拆成子 Ticket A、B，B `after` A（等 A 结束、复用 A 的 worktree）。每个 Ticket 只建模最新的 Assignment。
动作对应 `bundles/daily-tools/src/core/tickets.ts` 和 `assignments.ts`，行号写在规格的头注释里。
抽象掉的部分：Mandate 重新校验（视为总是通过）、暂停、followed Threads、inputs 的送达细节、两个以上的子 Ticket。
`MaxWakes = 2` 限制每个 Ticket 被唤醒的次数，使状态空间有限（1147 个不同状态）。

逐条检查（TLC 遇到第一个违反就停，所以每条单独跑）：

```
cd invariants/proofs/dovetail-daily-tools
./run-tlc.sh TicketSplit TypeOK EndedQuiet GateHolds SplitNoWorker NotStuck AfterRespected ChildImpliesParent
```

需要 Java 和 `/home/user/tools/tla2tools.jar`（可用环境变量 `TLA2TOOLS` 指定）。脚本为每条不变量生成临时 cfg 和临时
metadir，跑完删除，不留轨迹文件。也可以直接跑：
`java -XX:+UseParallelGC -cp /home/user/tools/tla2tools.jar tlc2.TLC -workers 4 -deadlock -config TicketSplit.cfg TicketSplit.tla`，
但这样只会报出第一条被违反的不变量。

本次结果（2026-12-05）：

| 不变量 | 清单编号 | 结果 | 最短反例轨迹 |
|---|---|---|---|
| TypeOK | T-7 | 成立（1147 状态，穷举） | — |
| EndedQuiet | T-1 | 成立 | — |
| GateHolds | T-2 | 成立 | — |
| SplitNoWorker | T-3 | 成立 | — |
| NotStuck | T-9 | **违反** | Initial → Split → HumanEnd(A) → Fail(B) → MessageLive(B) |
| AfterRespected | T-4 | **违反** | Initial → Split → Launch(A) → Ready(A) → Message(A) → Wake(A) |
| ChildImpliesParent | T-6 | **违反** | Initial → Split → Launch(A) → Ready(A) → HumanEnd(P) → Message(A) → Wake(A) |

三条违反都已在真实 Engine 上复现，见
`bundles/daily-tools/tests/invariants/tickets.invariant-cex.test.ts`（CEX-T-1/2/3）。
「成立」只对这个有界的抽象模型成立；真实代码上的同名不变量由
`tests/invariants/tickets.invariant.test.ts` 随机测试，状态记为「仅测试未证伪」。
