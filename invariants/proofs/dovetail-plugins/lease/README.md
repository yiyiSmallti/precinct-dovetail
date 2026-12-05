# LeaseView：组织工作区租约的本机视图（TLA+）

模型文件：`LeaseView.tla`，两份配置：

| 配置 | 含义 | 结果 |
|---|---|---|
| `LeaseView.cfg`（MaxGen=4, FIX=FALSE） | 现有代码的行为 | `LocalSingleWriter` 被违反，最短反例 6 个状态 |
| `LeaseViewFixed.cfg`（MaxGen=6, FIX=TRUE） | 修法（已在代码里实现，见下）：记住见过的最大 generation，丢弃更旧的事件和 acquire 响应 | 无错误：82724 个状态，23373 个不同状态，深度 26 |
| `LeaseViewFixedDeep.cfg`（MaxGen=8, FIX=TRUE） | 同上，更深一些 | 无错误：596704 个状态，168297 个不同状态，深度 34 |

## 运行

```sh
cd invariants/proofs/dovetail-plugins/lease
java -XX:+UseParallelGC -cp /home/user/tools/tla2tools.jar tlc2.TLC -workers 4 -config LeaseView.cfg LeaseView.tla
java -XX:+UseParallelGC -cp /home/user/tools/tla2tools.jar tlc2.TLC -workers 4 -config LeaseViewFixed.cfg LeaseView.tla
java -XX:+UseParallelGC -cp /home/user/tools/tla2tools.jar tlc2.TLC -workers 4 -config LeaseViewFixedDeep.cfg LeaseView.tla
```

TLC 会在当前目录写 `states/` 和 `LeaseView_TTrace_*.tla`，看完可以删掉。两份配置都设了
`CHECK_DEADLOCK FALSE`，因为 generation 有上界 MaxGen，到顶后没有后继状态是建模产物，不是死锁。

## 映射（模型 ↔ 代码）

| 模型 | 代码 |
|---|---|
| `AcquireStart` / `AcquireDone` | `workspaces.go:418 acquire()`：HTTP 请求在服务端一步发新代租约；响应进入 `inflight` 后可以任意延迟；`AcquireDone` 对应 `:457` 无条件 `w.LeaseToken, w.Holder = l.LeaseToken, l.Holder` |
| `Event` | `workspaces.go:588 leaseChanged()`：held∧mine∧token → 写 token；held（别人）→ 清空；released/expired/reclaimed∧mine → 清空 |
| `Renew` | `workspaces.go:657 renewAll()`：返回 409/404 并且 token 没变就清掉 |
| `TransferToTask` / `TaskReturns` | 把工作区派给云端任务（租约 transfer），以及任务结束后归还 |
| `BTakes` | 另一台设备拿走空闲租约或强制接管（reclaim） |
| `Expire` | 服务端惰性过期，不发事件（precinct-cloister `services/sync/src/app.ts`） |
| `tok` ≠ 0 | `w.holding()`，也就是 `LaunchHook`（`:1246`）认定本机可写，不注入 `PRECINCT_READ_ONLY` |
| 事件队列 `q` | 本设备的 SSE 流，FIFO；服务端 `notifyLease` 每换一次持有者就 generation+1，并给每台设备发事件，只有持有者那份带 token |

抽象掉的内容：
- token 用它的 generation 表示（每一代 token 唯一）。
- HTTP 请求和服务端处理合成一步。
- 不建模网络失败、org_token 刷新、运行时重启（leaseSettled）。

## 不变量

- `LocalSingleWriter == (Quiescent /\ tok /= 0) => holder \in {"A","none"}`：所有消息都处理完以后，如果本机认为自己可写，那么就没有别人持有租约。（只是过期、没人接手的情况允许，下次续约会重新拿到。）
- `TokenSound`：本机持有的 token 如果是当前这一代，服务端确实把租约给了 A。

## 反例（FIX=FALSE）

```
1 Init                         holder=none  tok=0
2 AcquireStart                 服务端发第 1 代给 A；响应还在路上；事件 (g1, A, held, t1) 入队
3 Event(g1)                    tok=1
4 BTakes                       B 拿到第 2 代；事件 (g2, B, held) 入队
5 Event(g2)                    tok=0（正确清掉）
6 AcquireDone(g1 的旧响应)      tok=1  ← 这时 B 持有租约，本机却又可写
```

用 `TransferToTask` 替换第 4 步也能得到同样的结果，此时本机和云端任务同时写。在真实代码里的复现见
`plugins/alcove/cloister/internal/core/lease_invariant_cex_test.go` 里的 `TestInvariantCexStaleAcquireResponse`。

## 修复（FIX=TRUE 对应的代码）

`workspaces.go` 里 `OrgWS.leaseFresh(g)`：每个工作区在内存里记住已处理过的最大 generation
（不落盘，重启后不会再有更旧的消息在路上）。`leaseChanged` 遇到更旧的事件直接丢弃；
`acquire` 的响应如果比已见过的更旧，不写 token，返回 `errReadOnly`（或在本机已经持有更新一代时返回
`false, nil`）；`lease_conflict` 里带的 current 同样按 generation 过滤。generation 为 0（未给出）
照旧接受，对应模型里 `Fresh(g) == g >= seen` 在 seen=0 时的情形。原反例测试已转正为
`plugins/alcove/cloister/internal/core/lease_invariant_fixed_test.go` 的 `TestInvariantCexStaleAcquireResponse`。
