---------------------------- MODULE LeaseView ----------------------------
(***************************************************************************)
(* 本机（设备 A）对一个组织工作区租约 workspace:<ws> 的“本地视图”模型。   *)
(*                                                                         *)
(* 对应代码：plugins/alcove/cloister/internal/core/workspaces.go           *)
(*   acquire()      —— HTTP 请求在 Cloister 端原子发出新一代租约，响应稍后 *)
(*                     到达；到达后无条件写 w.LeaseToken（行 457）。        *)
(*   leaseChanged() —— 事件流 lease.changed，按到达顺序处理（行 588 起）： *)
(*                     held∧mine∧token → 写 token；held → 清 token；       *)
(*                     其它（released/expired/reclaimed）∧mine → 清 token。*)
(*   renewAll()     —— 每 5 分钟续约；409/404 时若 token 未变则清掉。     *)
(*   LaunchHook()   —— 仅凭 w.holding()（LeaseToken≠""）决定运行时可写。  *)
(* 对应服务端：precinct-cloister services/sync/src/app.ts issueLease /    *)
(*   notifyLease：每次换持有者 generation+1，并按顺序给用户的每台设备发   *)
(*   lease.changed；只有持有设备那份带 token。过期是惰性的，不发事件。     *)
(*                                                                         *)
(* 抽象：token 用其 generation 表示（同代 token 唯一）；HTTP 请求与服务端  *)
(* 处理合成一步，响应进入 inflight 集合可任意延迟；事件流是 FIFO 序列。   *)
(* 不建模：网络失败、刷新 org_token、运行时重启（leaseSettled）本身。      *)
(* FIX=TRUE 时，本机记住见过的最大 generation，只接受不更旧的事件/响应。  *)
(***************************************************************************)
EXTENDS Naturals, Sequences, FiniteSets

CONSTANTS MaxGen, FIX

VARIABLES
  gen,       \* 服务端：当前代
  holder,    \* 服务端："none" | "A" | "B" | "task"
  q,         \* 给 A 的 lease.changed 事件队列（FIFO）
  inflight,  \* A 发出、尚未处理的 acquire 响应
  tok,       \* A 本地的 LeaseToken（用代号表示；0 = 无）
  seen       \* 仅 FIX：A 见过的最大代

vars == <<gen, holder, q, inflight, tok, seen>>

Ev(g, h, st) == [g |-> g, h |-> h, st |-> st, t |-> IF h = "A" /\ st = "held" THEN g ELSE 0]

Init == /\ gen = 0 /\ holder = "none" /\ q = <<>> /\ inflight = {}
        /\ tok = 0 /\ seen = 0

Fresh(g) == ~FIX \/ g >= seen

\* A 的 acquire：本地不持有时发起（代码在 renewAll / push / markWorkspace 多处调用）。
AcquireStart ==
  /\ tok = 0 /\ Cardinality(inflight) < 2 /\ gen < MaxGen
  /\ IF holder = "none"
       THEN /\ gen' = gen + 1 /\ holder' = "A"
            /\ q' = Append(q, Ev(gen + 1, "A", "held"))
            /\ inflight' = inflight \cup {[k |-> "ok", g |-> gen + 1]}
       ELSE /\ inflight' = inflight \cup {[k |-> "conflict", g |-> gen]}
            /\ UNCHANGED <<gen, holder, q>>
  /\ UNCHANGED <<tok, seen>>

\* acquire 的响应到达：ok 时无条件 w.LeaseToken = l.LeaseToken。
AcquireDone ==
  \E r \in inflight :
    /\ inflight' = inflight \ {r}
    /\ IF r.k = "ok" /\ Fresh(r.g)
         THEN /\ tok' = r.g /\ seen' = IF FIX THEN r.g ELSE seen
         ELSE UNCHANGED <<tok, seen>>
    /\ UNCHANGED <<gen, holder, q>>

\* 事件流按序处理 leaseChanged。
Event ==
  /\ q /= <<>>
  /\ LET e == Head(q) IN
       /\ q' = Tail(q)
       /\ IF ~Fresh(e.g) THEN UNCHANGED <<tok, seen>>
          ELSE /\ seen' = IF FIX THEN e.g ELSE seen
               /\ tok' = CASE e.st = "held" /\ e.h = "A" /\ e.t /= 0 -> e.t
                         [] e.st = "held"                          -> 0
                         [] OTHER -> IF e.h = "A" THEN 0 ELSE tok
  /\ UNCHANGED <<gen, holder, inflight>>

\* renewAll：token 不再有效（409 lease_conflict / 404）且未变 → 清掉。
Renew ==
  /\ tok /= 0
  /\ ~(holder = "A" /\ gen = tok)
  /\ tok' = 0
  /\ UNCHANGED <<gen, holder, q, inflight, seen>>

\* 派到云端：A 持有时把租约 transfer 给任务，本机随即只读。
TransferToTask ==
  /\ tok /= 0 /\ holder = "A" /\ gen = tok /\ gen < MaxGen
  /\ gen' = gen + 1 /\ holder' = "task"
  /\ q' = Append(q, Ev(gen + 1, "task", "held"))
  /\ tok' = 0
  /\ UNCHANGED <<inflight, seen>>

\* 任务暂停/结束，租约回到 A（带 token 的事件）。
TaskReturns ==
  /\ holder = "task" /\ gen < MaxGen
  /\ gen' = gen + 1 /\ holder' = "A"
  /\ q' = Append(q, Ev(gen + 1, "A", "held"))
  /\ UNCHANGED <<inflight, tok, seen>>

\* 另一台设备 B：空闲时取租约，或由用户在 B 上强制接走（reclaim）。
BTakes ==
  /\ holder /= "B" /\ gen < MaxGen
  /\ gen' = gen + 1 /\ holder' = "B"
  /\ q' = Append(q, Ev(gen + 1, "B", "held"))
  /\ UNCHANGED <<inflight, tok, seen>>

\* 惰性过期：不发事件。
Expire ==
  /\ holder \in {"A", "B"}
  /\ holder' = "none"
  /\ UNCHANGED <<gen, q, inflight, tok, seen>>

Next == AcquireStart \/ AcquireDone \/ Event \/ Renew \/ TransferToTask
        \/ TaskReturns \/ BTakes \/ Expire

Spec == Init /\ [][Next]_vars

Quiescent == q = <<>> /\ inflight = {}

(* 单写者（本地视图）：消息都处理完时，本机认为可写 ⇒ 没有别人持有租约。 *)
(* 本机认为可写而租约只是过期无人接手，允许（续约会重新取得）。           *)
LocalSingleWriter == (Quiescent /\ tok /= 0) => holder \in {"A", "none"}

(* 本机持有的 token 若是当前代，则服务端确实给了 A。 *)
TokenSound == (tok /= 0 /\ tok = gen) => holder \in {"A", "none"}

TypeOK == /\ gen \in 0..MaxGen /\ tok \in 0..MaxGen
          /\ holder \in {"none", "A", "B", "task"}
=============================================================================
