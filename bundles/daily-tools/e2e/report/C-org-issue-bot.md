# 成员 bot 接组织 Issue：通知归 bot、原标题、对话里的话交给卡片的任务

`pnpm exec vitest run --config e2e/c.config.ts e2e/c-org-issue-bot.spec.ts`。引擎一半是真实 Runtime：组织 Index 路由 Issue；阿桂的引擎接在脚本宿主上，宿主按 daily 边车给成员 bot 的样子握手（能力 `worktree`、对话开着），跑一张卡片的编码任务，同时在对话里跟阿桂说话。宿主一半是从这里跑的 daily 边车 Go 测试 `TestOrgIssueNoticesOnBot`：真实边车 + 脚本 Alcove 与脚本引擎，写下 Alcove 被要求显示的每一条。

## 1. 原标题（引擎）

- 组织 Index 收到 `issue.assigned`，meta.title「修复导航栏在窄屏下不能折叠的问题」，仓库 acme/gxqt-web；主 Session 的 `orchestrator_route` accept 写了英文标签「Fix navbar collapse on narrow screens」。
- 工单 44cae693454e93f861ac9af22fc55970：title「修复导航栏在窄屏下不能折叠的问题」，mandate.scope「Fix navbar collapse on narrow screens」，executor `bot:gxqt-dev`（按仓库钉给阿桂）。
- 宿主收到的 `ticket.changed`：title「修复导航栏在窄屏下不能折叠的问题」，state `awaiting_start`；startPlan 末行「执行者：阿桂（bot:gxqt-dev，接仓库 gxqt* 的代码 Issue）」。边车拿这个标题建卡（`cards.create` Title）、写方案卡，所以卡片和方案都是原标题。

## 2. 成员 bot 的对话与卡片任务（引擎，能力 `worktree`）

- 宿主声明 `task.local`、`schedule`、`tickets`、`worktree`（没有 `code`），对话开着：主 Session 有 `code_task`；`op start` 被拒（「This bot takes coding work only from board cards and organisation Issues…」），`op status` 可用。
- 卡片 card-1 的 `code.start`（direct，Issue i1）→ 任务 code-ff0ac28a「修复导航栏在窄屏下不能折叠的问题」；主理的实现回 BLOCKED（「要人定的事：窄屏的断点用 768px 还是 640px」）→ 停在「实现与自检」：「主理停下了：窄屏的断点用 768px 还是 640px」，卡片 card-1 的问题和主 Session 收到的「停在「实现与自检」」通知都是这句。
- 任务停着等人时，对话里说「明天上午十点提醒我开组会」：照常交给主 Session（Decision `ignore`，`conversation`），任务仍停着、没收到这句；消息下面附了还开着的任务：

```
[Your open coding tasks (code_task):
- code-ff0ac28a 「修复导航栏在窄屏下不能折叠的问题」 stage 实现与自检, waits for the person: 主理停下了：窄屏的断点用 768px 还是 640px, card card-1
A message about one of them goes to it with code_task op input, op retry when it only says to try again (the host is fixed, push again), or op stop when they say to stop. When it does not say which and only one is open, take it to be that one and say so in your answer. Open a new task only when the message clearly asks for other work.]
```

- 对话里说「编码任务 code-ff0ac28a：断点用 768px，做完提交、推送并开 PR」（点了任务 id）：Decision `ignore`（`codeInput`，task code-ff0ac28a），没有新工单（工单数 0），主 Session 没收到这句；对话当场回「已交给编码任务「修复导航栏在窄屏下不能折叠的问题」（code-ff0ac28a），它从「实现与自检」接着做。」；主理收到的 `task.input` 带着这句（「阶段：实现与自检」）；主 Session 被注入「编码任务 code-ff0ac28a 收到你的话…」。
- 主理又回 BLOCKED，照 12-20 现场的回报没有「要人定的事」：停着的原因是回报去掉「阶段 · 结论」那行后的正文「主理停下了：我这边只收到并已应用 `lss` 那条报错文案修改，未看到其它未送达的修改意见内容。⏎当前分支 diff 仍保留这处共用校验修改，`git diff --check` 和定向测试通过。⏎把那批意见原文贴过来，我马上继续处理。」，卡片和主 Session 的通知同样是这句，没有任何一条只写「需要你来定」。在卡片上回答「宽屏不变，窄屏按 768px 折叠」：Decision `ignore`（`codeInput`），主理收到这句，卡片回到 running；主 Session 没收到，没有新工单。
- 主理第三次只回「结论：ISSUES」、别的没写：停着的原因是「主理报告还有问题，需要你来定」。只说「停止」（没点名）→ 照常交给主 Session（`conversation`），引擎不替它认定，任务仍停着；对话里说「「修复导航栏在窄屏下不能折叠的问题」停止」（用完整标题点名）→ 任务结束（stopped），对话回「编码任务「修复导航栏在窄屏下不能折叠的问题」（code-ff0ac28a）停下了。」，仍没有新工单。
- 卡片 card-2 的任务 code-0751ce33 在「计划」里跑着（不在等人）：对话里说「这个改完记得把前后对比截图发我」→ 照常交给主 Session，消息下面列着这个任务（已结束的 code-ff0ac28a 不列）。
  `prompts/conversation.md` 同时写明：关于这些任务的话用 `code_task op input` 交给它；没说哪个而只有一个开着时，模型认定是它并在回答里说明；只有明确是别的活才开新任务。

## 3. 通知落在哪（daily 边车，`go test ./sidecar -run TestOrgIssueNoticesOnBot`）

- 阿桂的 Issue i1（仓库 acme/gxqt-web，按 gxqt* 钉给阿桂）：收到 `bots.post` → gxqt-dev `org-issue-plan-iss-1`「组织 · 收到新 Issue」：「组织把 Issue「修复导航栏在窄屏下不能折叠的问题」交给了阿桂（仓库 acme/gxqt-web）。组织的 Index 正在拟定方案，你审核通过后阿桂才会开工。」。
- 引擎发来 `ticket.changed`（awaiting_start，executor `bot:gxqt-dev`）：方案 `bots.post` → gxqt-dev `org-issue-plan-iss-1`「组织 · 阿桂 · Issue 方案待审核」 [通过并开工 / 退回待分派]，正文首行「阿桂接手的 Issue「修复导航栏在窄屏下不能折叠的问题」，开工后是阿桂看板上的同名卡片。」。
- 同一工单的任务面板行 `tasks.upsert`（任务面板） `tk-1`「修复导航栏在窄屏下不能折叠的问题」 executor `bot:gxqt-dev` [开工 / 退回]：待处理里这条审批归阿桂（Alcove 按 executor `bot:<id>` 显示 bot 名、计入它的角标），标题是 Issue 原标题。
- 在阿桂的对话里点「通过并开工」→ 组织 Index 的引擎收到 `plan.update` {"change":{"kind":"start"},"id":"tk-1"}；卡片变成 `bots.post` → gxqt-dev `org-issue-plan-iss-1`「组织 · 阿桂 · Issue 方案已通过」；引擎随后的 `ticket.changed`（queued）让面板行变成 `tasks.upsert`（任务面板） `tk-1`「修复导航栏在窄屏下不能折叠的问题」 executor `bot:gxqt-dev`，按钮没了。
- 反过来，阿桂的另一个 Issue i4：在面板行点「退回」（`onTaskEdit`）→ 引擎收到 `plan.update` {"change":{"kind":"return"},"id":"tk-4"}；阿桂对话里的方案卡变成 `bots.post` → gxqt-dev `org-issue-plan-iss-4`「组织 · 阿桂 · Issue 已退回或取消」。
- 云端的「方案暂未就绪」：cloister 把 outbox 消息 meta 里的 issue_id、repo 随 `org.notify` 带过来（cloister 的 TestJoinApproveTurnAndWipe 覆盖这一半）。带 acme/gxqt-web 的去了 `bots.post` → gxqt-dev `org-msg-retry_iss-1`「组织」；没有仓库的（老服务端或 Issue 没仓库）照旧 `inbox.post`（Index 对话） `org-msg-retry_iss-2`「组织」。
- Index 对话里没有任何一条关于阿桂这个 Issue 的消息。
- 对照：另一仓库的 Issue i2 收到时没有成员 bot 接，留在 Index 对话；路由给编码（组织）后仍归 Index：方案 `inbox.post`（Index 对话） `org-issue-plan-iss-2`「组织 · Issue 方案待审核」 [通过并开工 / 退回待分派]，面板行 `tasks.upsert`（任务面板） `tk-2`「整理接口文档」 executor `code` [开工 / 退回]（组织 bot 的对话里来消息 Alcove 不提醒，也不进待处理，放过去会没人看见）。
- 收到时没有成员 bot 接（比如 Alcove 的 bot 清单晚到）、方案又给了阿桂的 i3：方案去了 `bots.post` → gxqt-dev `org-issue-plan-iss-3`「组织 · 阿桂 · Issue 方案待审核」 [通过并开工 / 退回待分派]，Index 对话同一 id 换成 `inbox.post`（Index 对话） `org-issue-plan-iss-3`「组织 · Issue 已转交」：「Issue「首页加载慢」的方案和进展改在阿桂的对话里。」。

Alcove 被要求显示的全部条目（按顺序）：

1. `bots.post` → gxqt-dev `org-issue-plan-iss-1`「组织 · 收到新 Issue」
1. `bots.post` → gxqt-dev `org-issue-plan-iss-1`「组织 · 阿桂 · Issue 方案待审核」 [通过并开工 / 退回待分派]
1. `tasks.upsert`（任务面板） `tk-1`「修复导航栏在窄屏下不能折叠的问题」 executor `bot:gxqt-dev` [开工 / 退回]
1. `bots.post` → gxqt-dev `org-issue-plan-iss-1`「组织 · 阿桂 · Issue 方案已通过」
1. `tasks.upsert`（任务面板） `tk-1`「修复导航栏在窄屏下不能折叠的问题」 executor `bot:gxqt-dev`
1. `bots.post` → gxqt-dev `org-issue-plan-iss-4`「组织 · 收到新 Issue」
1. `bots.post` → gxqt-dev `org-issue-plan-iss-4`「组织 · 阿桂 · Issue 方案待审核」 [通过并开工 / 退回待分派]
1. `tasks.upsert`（任务面板） `tk-4`「管理后台加暗色主题」 executor `bot:gxqt-dev` [开工 / 退回]
1. `bots.post` → gxqt-dev `org-issue-plan-iss-4`「组织 · 阿桂 · Issue 已退回或取消」
1. `inbox.post`（Index 对话） `org-issue-plan-iss-2`「组织 · 收到新 Issue」
1. `inbox.post`（Index 对话） `org-issue-plan-iss-2`「组织 · Issue 方案待审核」 [通过并开工 / 退回待分派]
1. `tasks.upsert`（任务面板） `tk-2`「整理接口文档」 executor `code` [开工 / 退回]
1. `inbox.post`（Index 对话） `org-issue-plan-iss-3`「组织 · 收到新 Issue」
1. `bots.post` → gxqt-dev `org-issue-plan-iss-3`「组织 · 阿桂 · Issue 方案待审核」 [通过并开工 / 退回待分派]
1. `inbox.post`（Index 对话） `org-issue-plan-iss-3`「组织 · Issue 已转交」
1. `tasks.upsert`（任务面板） `tk-3`「首页加载慢」 executor `bot:gxqt-dev` [开工 / 退回]
1. `inbox.post`（Index 对话） `org-msg-ack_iss-2`「组织」
1. `bots.post` → gxqt-dev `org-msg-retry_iss-1`「组织」
1. `inbox.post`（Index 对话） `org-msg-retry_iss-2`「组织」

## 4. 卡住了之后说「重试」（引擎，能力 `worktree`）

- 卡片 card-3、card-4 各一个编码任务（code-04e372fc、code-b188f641），实现 PASS 后 `worktree.commit` 被宿主连拒三次（5 秒、10 秒后各重试一次）：卡片转 waiting「commit 这一步连续 3 次没做成（从 2026-12-21T07:34:19.182Z 起），最近一次：hand call: device 本机 unreachable；我在隔一阵重试」，主 Session 收到「卡住了」：「…要人定：处理好宿主那边后说「重试」，我马上再试；或者说「停止」。」
- 对话里说「宿主那边修好了，马上重试」（没点名）：交给主 Session，消息下面列着「code-04e372fc … stage 交付, stuck, waits for the person」，并写明只说再试的用 `code_task op retry`。
- 主 Session 调 `op retry`：回 `{ delivered: true }`，任务的 inputs 仍是空的；第 4 次提交在 2 ms 后就发出（不等 20 秒的退避）并成功，接着推送，任务到「交还」；主理一条 `task.input` 也没收到；卡片换成 compare 页，主 Session 收到「恢复」。
- 卡片 card-4 上只回「重试」：Decision `ignore`（`codeInput`），不经主 Session；第 4 次提交在 4 ms 后发出并成功，到「交还」，主理没收到任何输入，卡片换成 compare 页；主 Session 被告知「…马上再试。」。
- 都推上去之后再 `op retry`：回 `delivered: false`（「Nothing to retry: no refused push and no stuck step…」）。`op input`「分页改成每页 20 条」照旧交给主理（「阶段：跟进修复」，「插话，按它改」带着原话）。

