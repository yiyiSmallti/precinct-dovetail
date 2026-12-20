# 代码 Issue 第一次拉起失败：留着负责人、带真实原因、能重试

`pnpm exec vitest run --config e2e/c.config.ts e2e/c-launch-refused.spec.ts`：真实引擎 + 真实宿主线协议，脚本宿主扮演 Alcove daily 边车，按脚本拒绝主理的拉起（原因取 Alcove `worktree.RemoteBase` 的写法，远端地址里带令牌），记下引擎发出的每个调用和要复制的行。

## 成员的 bot：编码卡片的主理拉起被拒

- 宿主声明 `task.local`、`schedule`、`tickets`、`worktree`；两张卡片各一个 `code.start`（direct，带 Issue），宿主给的原因是「git fetch 失败：fatal: Authentication failed for 'https://lss:<令牌>@gitea.example/acme/app.git/'」。
- card-1（先接下、再以 `failed` 事件说明）：任务 code-ddc3a12d 结束为 refused；`card.update` card-1 → `failed`，question「git fetch 失败：fatal: Authentication failed for 'https://***@gitea.example/acme/app.git/'」。
- card-2（`accepted: false` 带原因）：任务 code-58fadd5b 结束为 refused；`card.update` card-2 → `failed`，question「git fetch 失败：fatal: Authentication failed for 'https://***@gitea.example/acme/app.git/'」。
- 引擎发给宿主的 10 个调用里都没有令牌，地址写成 `https://***@gitea.example/…`。

## 组织的 Index：Issue 的 Ticket 收到回报

- 宿主声明 `task.project`、复制 bot 工作区；Issue i1 的派单接下后 Ticket 05143d43589b7d5d6a92cf78feffe5fb 的任务 038c75e12cedc8ccf7a9adad7f94f9a6 在跑。
- daily 边车现在为拉起失败的卡片发 `report`（state `blocked`，final false）：引擎记成 blocked，summary「git fetch 失败：fatal: Authentication failed for 'https://***@gitea.example/acme/app.git/'」；要复制的 `ticket` 行（连廊的 projection 读它）最后一个任务的回报是 `blocked`，Ticket 没有结束。连廊对 blocked 回报把 Issue 记成「受阻」并带上这段原因，负责人不变（`failed`、`dropped` 才退回待分派）。
- 人要求重试（`orchestrator_ticket_retry`）后，宿主收到新任务 4af380799d071a9790f576ad6a0f212b 的 `task.launch`。
- 对照：以前发的 `failed` 事件（「「阿桂」的任务结束了，没有交付」）让 Ticket 302ccd4a19f1f6cceed10151622592de 复制出去的回报是 `failed`，连廊据此把 Issue 退回待分派。

## 组织的 Index：宿主当场拒绝 Issue 的派单

- 宿主声明 `task.project`、复制 bot 工作区；三个 Issue 各自开工后，宿主对 `task.launch` 当场回 `accepted: false`，原因取三处拒绝的原话。
- i1，daily 边车 orgcode.launch（仓库不符合 bot 的规则）：`task.launch` 回 `accepted: false`；复制出去的 `ticket` 行最后一个任务的回报是 `blocked`，summary「The host did not start the task: 「阿桂」只接仓库符合 gxqt* 的代码 Issue，这个 Issue 的仓库是 acme/app」；Ticket 没有结束，派单留在 pending，面板状态 `waiting`。
- i2，连廊插件（没有代码工作区）：`task.launch` 回 `accepted: false`；复制出去的 `ticket` 行最后一个任务的回报是 `blocked`，summary「The host did not start the task: 仓库 acme/app 还没有对应本机的工作区：请在连廊设置的「组织工作区」里把它的一份 clone 设为这个仓库的代码工作区」；Ticket 没有结束，派单留在 pending，面板状态 `waiting`。
- i3，宿主的其它拒绝（原话里带远端地址和令牌）：`task.launch` 回 `accepted: false`；复制出去的 `ticket` 行最后一个任务的回报是 `blocked`，summary「The host did not start the task: Alcove 没有开始这个任务：git fetch 失败：fatal: Authentication failed for 'https://***@gitea.example/acme/app.git/'」；Ticket 没有结束，派单留在 pending，面板状态 `waiting`。
- 引擎发给宿主的调用和复制出去的行里都没有令牌。
- i2 在连廊设置里设好代码工作区后人要求重试（`orchestrator_ticket_retry`）：宿主接下新任务 9485a541f6c639083971bba5e5b90fa9，派单在跑。

