# 代码 Issue 第一次拉起失败：留着负责人、带真实原因、能重试

`pnpm exec vitest run --config e2e/c.config.ts e2e/c-launch-refused.spec.ts`：真实引擎 + 真实宿主线协议，脚本宿主扮演 Alcove daily 边车，按脚本拒绝主理的拉起（原因取 Alcove `worktree.RemoteBase` 的写法，远端地址里带令牌），记下引擎发出的每个调用和要复制的行。

## 成员的 bot：编码卡片的主理拉起被拒

- 宿主声明 `task.local`、`schedule`、`tickets`、`worktree`；两张卡片各一个 `code.start`（direct，带 Issue），宿主给的原因是「git fetch 失败：fatal: Authentication failed for 'https://lss:<令牌>@gitea.example/acme/app.git/'」。
- card-1（先接下、再以 `failed` 事件说明）：任务 code-cdce8cc7 结束为 refused；`card.update` card-1 → `failed`，question「git fetch 失败：fatal: Authentication failed for 'https://***@gitea.example/acme/app.git/'」。
- card-2（`accepted: false` 带原因）：任务 code-0bf5fa3f 结束为 refused；`card.update` card-2 → `failed`，question「git fetch 失败：fatal: Authentication failed for 'https://***@gitea.example/acme/app.git/'」。
- 引擎发给宿主的 10 个调用里都没有令牌，地址写成 `https://***@gitea.example/…`。

## 组织的 Index：Issue 的 Ticket 收到回报

- 宿主声明 `task.project`、复制 bot 工作区；Issue i1 的派单接下后 Ticket cfd4ef1a25099d3829d291da42282c14 的任务 cd0a51d7f8cf865fd6c77de6a8683dc7 在跑。
- daily 边车现在为拉起失败的卡片发 `report`（state `blocked`，final false）：引擎记成 blocked，summary「git fetch 失败：fatal: Authentication failed for 'https://***@gitea.example/acme/app.git/'」；要复制的 `ticket` 行（连廊的 projection 读它）最后一个任务的回报是 `blocked`，Ticket 没有结束。连廊对 blocked 回报把 Issue 记成「受阻」并带上这段原因，负责人不变（`failed`、`dropped` 才退回待分派）。
- 人要求重试（`orchestrator_ticket_retry`）后，宿主收到新任务 774b99250465f7aa1aca53e7eedcca39 的 `task.launch`。
- 对照：以前发的 `failed` 事件（「「阿桂」的任务结束了，没有交付」）让 Ticket 886bafb2fcb009583d79e346b97c881f 复制出去的回报是 `failed`，连廊据此把 Issue 退回待分派。

