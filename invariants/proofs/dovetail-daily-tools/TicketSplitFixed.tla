------------------------- MODULE TicketSplitFixed -------------------------
(***************************************************************************)
(* 修复后（分支 fix-E）的 TicketSplit：与 TicketSplit.tla 相同，只改了 Message、MessageLive、Wake  *)
(* 三个动作，对应 tickets.ts 的 attachable（祖先被人停掉则拒绝）、addInput（after 已满足且没有   *)
(* 祖先等开工才重新 launch）、wake（依赖它的兄弟 live 时不恢复；恢复子 Ticket 时重新打开父）。    *)
(* 其余注释沿用原模型。                                                                            *)
(* Ticket / 子 Ticket 生命周期的抽象模型（bundles/daily-tools/src/core/tickets.ts、assignments.ts）。 *)
(*                                                                         *)
(* 对象：父 Ticket P 拆成两个子 Ticket A、B，B 的 after = A（等 A 结束、复用 A 的 worktree）。      *)
(* 每个 Ticket 只建模「最新的 Assignment」的状态（代码里 newAssignment 前总会先结束上一个，见   *)
(* 不变量 T-5 的随机测试），以及：是否 live、谁结束的、是否等开工确认（awaitingStart）、       *)
(* 是否已拆分、launch 是否已排队（executor.start 被调用、assignment 仍 pending）、              *)
(* 是否有等着的人的消息（ended ticket 的 undelivered 里有 human trigger）。                     *)
(*                                                                         *)
(* 动作与代码的对应（行号指 src/core/tickets.ts）：                                             *)
(*   Create      Tickets.create          :42   gated = isProjectDispatch                         *)
(*   Split       Tickets.split           :274  先结束父的首个 assignment，子 A 不等/等父的 gate *)
(*   Launch      launch 效果 → Assignments.started（dsh.ts launchQueued / host.ts launch）      *)
(*   Ready       Assignments.report ready → Tickets.end(executor, completed) → afterChildEnded  *)
(*   Fail        Assignments.report failed（ticket 仍 live，等人）                               *)
(*   Retry       Tickets.retry           :221                                                   *)
(*   PlanStart   planUpdate start        :349                                                   *)
(*   PlanReturn  planUpdate return       :369（结束 by human）                                   *)
(*   Cancel      planUpdate cancel / stop（结束 by human）                                       *)
(*   Message     有人的消息到达已结束的 ticket（attach 或订阅线程 fan-out → addInput）            *)
(*   MessageLive 有人的消息到达 live 的 ticket（addInput :521 的重新 launch 分支）                 *)
(*   Wake        Tickets.wake            :539                                                   *)
(*   afterChildEnded :456 在 End 里同步执行（与代码一样在同一事务里）。                            *)
(* 抽象掉的：Mandate 重新校验（取「总是通过」）、暂停、followed Threads（取没有 follows）、       *)
(* inputs 的读/送达细节、多于两个子 Ticket。                                                      *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

Tickets == {"P", "A", "B"}
Children == {"A", "B"}
After == [t \in Tickets |-> IF t = "B" THEN "A" ELSE "none"]
CONSTANT MaxWakes

VARIABLES exists, live, endedBy, asg, report, queued, awaiting, split, msg, wakes
vars == <<exists, live, endedBy, asg, report, queued, awaiting, split, msg, wakes>>

AfterMet(t) == IF After[t] = "none" THEN TRUE ELSE exists[After[t]] /\ ~live[After[t]]

Init ==
  /\ exists = [t \in Tickets |-> t = "P"]
  /\ live = [t \in Tickets |-> t = "P"]
  /\ endedBy = [t \in Tickets |-> "none"]
  /\ asg = [t \in Tickets |-> IF t = "P" THEN "pending" ELSE "none"]
  /\ report = [t \in Tickets |-> "none"]
  /\ awaiting \in {[t \in Tickets |-> FALSE], [t \in Tickets |-> t = "P"]}
  /\ queued = [t \in Tickets |-> t = "P" /\ ~awaiting["P"]]
  /\ split = [t \in Tickets |-> FALSE]
  /\ msg = [t \in Tickets |-> FALSE]
  /\ wakes = 0

\* Tickets.end(t) 的效果，连同 afterChildEnded 对父的结算（只做一层：P 是唯一的父）。
\* 结束 t；若 t 是子 Ticket，按 afterChildEnded 释放依赖者、在所有子都结束时结束父。
\* 若 t 是已拆分的父，先级联结束子（代码 :674，parent 先持久化）。
End(t, by) ==
  LET l1 == [live EXCEPT ![t] = FALSE]
      e1 == [endedBy EXCEPT ![t] = by]
      a1 == [asg EXCEPT ![t] = IF asg[t] = "none" THEN "none" ELSE "ended"]
      q1 == [queued EXCEPT ![t] = FALSE]
      \* 父级联：split 的父结束时，所有 live 子以同样的 by 结束
      cascade == t = "P" /\ split["P"]
      l2 == IF cascade THEN [u \in Tickets |-> IF u \in Children /\ exists[u] THEN FALSE ELSE l1[u]] ELSE l1
      e2 == IF cascade THEN [u \in Tickets |-> IF u \in Children /\ exists[u] /\ live[u] THEN by ELSE e1[u]] ELSE e1
      a2 == IF cascade THEN [u \in Tickets |-> IF u \in Children /\ exists[u] /\ a1[u] # "none" THEN "ended" ELSE a1[u]] ELSE a1
      q2 == IF cascade THEN [u \in Tickets |-> IF u \in Children THEN FALSE ELSE q1[u]] ELSE q1
      \* 子结束：父 live 且不等开工时，释放 after = t 的 live、不等开工的兄弟（dispatchChild：pending 才 start）
      isChild == t \in Children
      parentLive == l2["P"]
      release == {u \in Children : isChild /\ parentLive /\ ~awaiting["P"] /\ After[u] = t /\ l2[u] /\ ~awaiting[u] /\ a2[u] = "pending"}
      q3 == [u \in Tickets |-> IF u \in release THEN TRUE ELSE q2[u]]
      \* 全部子都结束：父结算并结束（outcome 不影响本模型）
      allDone == isChild /\ parentLive /\ \A u \in Children : exists[u] => ~l2[u]
      l4 == IF allDone THEN [l2 EXCEPT !["P"] = FALSE] ELSE l2
      e4 == IF allDone THEN [e2 EXCEPT !["P"] = "executor"] ELSE e2
  IN /\ live' = l4 /\ endedBy' = e4 /\ asg' = a2 /\ queued' = q3

Split ==
  /\ live["P"] /\ ~split["P"] /\ asg["P"] \in {"pending", "running"} /\ report["P"] = "none"
  /\ split' = [split EXCEPT !["P"] = TRUE]
  /\ exists' = [t \in Tickets |-> TRUE]
  /\ live' = [t \in Tickets |-> IF t \in Children THEN TRUE ELSE live[t]]
  /\ asg' = [t \in Tickets |-> IF t = "P" THEN "ended" ELSE "pending"]
  /\ awaiting' = [t \in Tickets |-> IF t = "A" THEN awaiting["P"] ELSE awaiting[t]]
  /\ queued' = [t \in Tickets |-> IF t = "A" THEN ~awaiting["P"] ELSE IF t = "P" THEN FALSE ELSE queued[t]]
  /\ UNCHANGED <<endedBy, report, msg, wakes>>

Launch(t) ==
  /\ exists[t] /\ live[t] /\ queued[t] /\ asg[t] = "pending"
  /\ asg' = [asg EXCEPT ![t] = "running"] /\ queued' = [queued EXCEPT ![t] = FALSE]
  /\ UNCHANGED <<exists, live, endedBy, report, awaiting, split, msg, wakes>>

Ready(t) ==
  /\ exists[t] /\ live[t] /\ asg[t] = "running"
  /\ report' = [report EXCEPT ![t] = "ready"]
  /\ End(t, "executor")
  /\ UNCHANGED <<exists, awaiting, split, msg, wakes>>

Fail(t) ==
  /\ exists[t] /\ live[t] /\ asg[t] \in {"running", "pending"} /\ ~awaiting[t] /\ report[t] # "failed"
  /\ report' = [report EXCEPT ![t] = "failed"]
  \* 一次失败的 launch（launchFailed）或 worker 报告 failed：排着的 launch 已经用掉了。
  /\ queued' = [queued EXCEPT ![t] = FALSE]
  /\ UNCHANGED <<exists, live, endedBy, asg, awaiting, split, msg, wakes>>

Retry(t) ==
  /\ exists[t] /\ live[t] /\ report[t] = "failed" /\ ~awaiting[t] /\ ~split[t] /\ AfterMet(t)
  /\ asg' = [asg EXCEPT ![t] = "pending"] /\ queued' = [queued EXCEPT ![t] = TRUE]
  /\ report' = [report EXCEPT ![t] = "none"]
  /\ UNCHANGED <<exists, live, endedBy, awaiting, split, msg, wakes>>

PlanStart(t) ==
  /\ exists[t] /\ live[t] /\ awaiting[t]
  /\ IF split[t]
       THEN LET go == {u \in Children : live[u] /\ AfterMet(u)}
            IN /\ awaiting' = [u \in Tickets |-> IF u = t \/ u \in go THEN FALSE ELSE awaiting[u]]
               /\ queued' = [u \in Tickets |-> IF u \in go /\ asg[u] = "pending" THEN TRUE ELSE queued[u]]
       ELSE /\ awaiting' = [awaiting EXCEPT ![t] = FALSE]
            /\ queued' = [queued EXCEPT ![t] = asg[t] = "pending"]
  /\ UNCHANGED <<exists, live, endedBy, asg, report, split, msg, wakes>>

HumanEnd(t) ==
  /\ exists[t] /\ live[t]
  /\ End(t, "human")
  /\ UNCHANGED <<exists, report, awaiting, split, msg, wakes>>

\* 修复：父被人停掉后，attachable 拒绝附到子 Ticket（ticketStopped）。
Message(t) ==
  /\ exists[t] /\ ~live[t] /\ endedBy[t] = "executor" /\ ~msg[t]
  /\ ~(t \in Children /\ endedBy["P"] = "human")
  /\ msg' = [msg EXCEPT ![t] = TRUE]
  /\ UNCHANGED <<exists, live, endedBy, asg, report, queued, awaiting, split, wakes>>

\* 人的消息到达 live 的 Ticket（Tickets.addInput :521）：解除 waitsForPerson；pending 的 Assignment 在
\* 「不等人、不等开工、没有 after」时重新排 launch —— 代码里是 `!ticket.after`，不是「after 已满足」。
MessageLive(t) ==
  /\ exists[t] /\ live[t] /\ report[t] = "failed"
  /\ report' = [report EXCEPT ![t] = "none"]
  \* 修复：after 已满足、且没有祖先等开工时，与没有 after 的 Ticket 一样重新排 launch。
  /\ queued' = [queued EXCEPT ![t] = queued[t] \/ (asg[t] = "pending" /\ ~awaiting[t] /\ AfterMet(t) /\ ~(t \in Children /\ awaiting["P"]))]
  /\ UNCHANGED <<exists, live, endedBy, asg, awaiting, split, msg, wakes>>

\* Tickets.wake：ended、不是 human 结束、有等着的人的消息、不等开工、未拆分、after 已满足 → 恢复。
\* 修复：依赖它（复用它 worktree）的兄弟还 live 时不恢复；父被人停掉时不恢复；恢复子 Ticket 时重新打开已结束的父。
DependentLive(t) == \E u \in Children : exists[u] /\ After[u] = t /\ live[u]
Wake(t) ==
  /\ wakes < MaxWakes
  /\ exists[t] /\ ~live[t] /\ endedBy[t] # "human" /\ msg[t]
  /\ ~awaiting[t] /\ ~split[t] /\ AfterMet(t)
  /\ ~DependentLive(t) /\ ~(t \in Children /\ endedBy["P"] = "human")
  /\ live' = [u \in Tickets |-> IF u = t \/ (t \in Children /\ u = "P") THEN TRUE ELSE live[u]]
  /\ endedBy' = [u \in Tickets |-> IF u = t \/ (t \in Children /\ u = "P") THEN "none" ELSE endedBy[u]]
  /\ asg' = [asg EXCEPT ![t] = "pending"] /\ queued' = [queued EXCEPT ![t] = TRUE]
  /\ report' = [report EXCEPT ![t] = "none"] /\ msg' = [msg EXCEPT ![t] = FALSE]
  /\ wakes' = wakes + 1
  /\ UNCHANGED <<exists, awaiting, split>>

Next ==
  \/ Split
  \/ \E t \in Tickets : Launch(t) \/ Ready(t) \/ Fail(t) \/ Retry(t) \/ PlanStart(t) \/ HumanEnd(t) \/ Message(t) \/ MessageLive(t) \/ Wake(t)

Spec == Init /\ [][Next]_vars

TypeOK == /\ asg \in [Tickets -> {"none", "pending", "running", "ended"}]
          /\ endedBy \in [Tickets -> {"none", "executor", "human"}]

\* T-1 结束的 Ticket 没有在跑的 Assignment，也没有排着的 launch。
EndedQuiet == \A t \in Tickets : exists[t] /\ ~live[t] => asg[t] \in {"none", "ended"} /\ ~queued[t]
\* T-2 等开工确认的 Ticket 不跑也不排 launch。
GateHolds == \A t \in Tickets : exists[t] /\ awaiting[t] => asg[t] # "running" /\ ~queued[t]
\* T-3 已拆分的父没有自己的 worker。
SplitNoWorker == \A t \in Tickets : split[t] => asg[t] \in {"none", "ended"} /\ ~queued[t]
\* T-4 after 依赖：B 只在 A 已结束时才跑（两者共用 A 的 worktree，不能同时有 worker）。
AfterRespected == \A t \in Children : exists[t] /\ After[t] # "none" /\ (asg[t] = "running" \/ queued[t]) => ~live[After[t]]
\* T-6 子 Ticket live 时父也 live（父的结算只在全部子结束时做一次）。
ChildImpliesParent == \A t \in Children : exists[t] /\ live[t] => live["P"]
\* T-7 不卡死（安全形式）：live、未拆分、pending 且没排 launch 的 Ticket，一定是在等人（开工确认 / failed 报告）或等 after。
NotStuck == \A t \in Tickets : exists[t] /\ live[t] /\ ~split[t] /\ asg[t] = "pending" /\ ~queued[t]
              => awaiting[t] \/ report[t] = "failed" \/ ~AfterMet(t) \/ (t \in Children /\ awaiting["P"])

=============================================================================
