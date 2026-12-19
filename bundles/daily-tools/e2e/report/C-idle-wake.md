# 编码任务在重试退避中，引擎空闲退出后按时重试

`pnpm exec vitest run --config e2e/c.config.ts e2e/c-idle-wake.spec.ts`：真实引擎 + 真实宿主线协议，脚本宿主扮演 Alcove daily 边车（成员 bot，能力 `task.local`、`schedule`、`tickets`、`worktree`）。宿主拒绝前三次 `worktree.commit`，在第三次之后问 `engine.idle`；引擎退出后，宿主只在引擎留下的唤醒到点时拉起新引擎，期间没有任何输入。

## 时间线

- +0.1s 第 1 次 `worktree.commit` 还在宿主那里时问 `engine.idle`：{"quiescent":false,"retryAfterMs":1000}（在跑的 Effect 不让引擎退出）
- +0.1s `worktree.commit` 被拒：worktree.commit: the executor switched the worktree to branch other (expected alcove/code-x)
- +6.0s `worktree.commit` 被拒：worktree.commit: the executor switched the worktree to branch other (expected alcove/code-x)
- +16.0s `worktree.commit` 被拒：worktree.commit: the executor switched the worktree to branch other (expected alcove/code-x)
- +16.0s `card.update` card-1 → `waiting`：commit 这一步连续 3 次没做成（从 2026-12-19T11:59:55.405Z 起），最近一次：worktree.commit: the executor switched the worktree to branch other (expected alcove/code-x)；我在隔一阵重试
- 主 Session 收到注入的通知「编码任务 … 卡住了（等你）」（不唤醒），带拒绝原因；卡片任务没有自己的会话，不发 `channel.send`
- +16.0s `engine.idle` → {"quiescent":true,"pendingOutbox":0}；之前 `schedule.set` effects-wake 到 +36.0s
- 引擎退出后 SQLite 里的 codeStep：attempts=3，due=+36.0s，与唤醒时间相同
- +36.0s 唤醒到点：期间宿主没收到任何调用，也没有别的输入；宿主拉起新引擎（同一状态目录）
- +36.0s 新引擎的第 4 次 `worktree.commit` 成功（唤醒后 0.0s）
- 新引擎的主 Session 收到「恢复」通知
- 新引擎接着做：卡片 waiting → waiting，`worktree.publish` 一次，任务停在「交还」

## 结论

- 引擎退出前把重试的到期时间交给宿主的定时器（日程动作 `wake`，id `effects-wake`），没有它时这次重试要等下一条消息才会发生。
- 新引擎在唤醒时间被拉起，第 4 次提交成功，任务接着推送；卡住时卡片转为 `waiting` 并写明原因，推送后换成 compare 页；主 Session 收到一次「卡住了」，恢复后再收到一次「恢复」。
