# 组织 Issue 卡片被收回又派回后，编码任务接着做

`pnpm exec vitest run --config e2e/c.config.ts e2e/c-card-resume.spec.ts`：真实引擎 + 真实宿主线协议，脚本宿主扮演 Alcove daily 边车与两个执行者，照 daily 边车的做法在卡片被收回时发 `code.stop`（`by: "card"`），卡片派回或边车启动时发 `code.resume`；卡片不在这个 bot 手里时，`card.update` 回 `-32602`（宿主的做法）。记下每个调用。

## 停在「独立审查」时卡片被收回又派回

- 卡片 card-1 的 `code.start`（direct，带 Issue i1），任务 code-f6030a9f，worktree `code-f6030a9f`：主理实现 PASS、提交 c1，第一个审查者 `code-f6030a9f-review-1` 起了但没回报。
- 边车照 onCardStopped 发 `code.stop { by: "card" }`，紧接着照 onCardAssigned 发 `code.resume`（不等停止那一步做完），回 `{"id":"code-f6030a9f","resumed":true}`。
- 停止只停了原来的两个执行者：`code-f6030a9f-owner`、`code-f6030a9f-review-1`；之后 `worktree.restore` 到 c1，再起 `code-f6030a9f-review-2`。
- `task.launch` 依次：`code-f6030a9f-owner`（worktree code-f6030a9f，base remote-default）、`code-f6030a9f-review-1`（worktree code-f6030a9f）、`code-f6030a9f-review-2`（worktree code-f6030a9f）；计划只拉起一次，基线仍是 base000。
- 卡片：收回期间没有发 cancelled；派回后第一条 `card.update` 是 running、question 为空、note「Alcove 重启后接着做：从「独立审查」继续，worktree 和分支 alcove/code-f6030a9f 不变，已有的提交都在。」；最后 waiting（compare 页）。主 Session 收到「编码任务 code-f6030a9f 恢复」。
- 历史：intake/started → plan/planned → implement/pass → review/stop → review/resume → review/clean → deliver/published_no_pr。
- 边车启动时再问一次：回 `resumed: false`（任务在跑），没有再拉起执行者。

## 停在「实现与自检」、按升级前的样子停下（12-18 卡住的那种）

- 卡片 card-2，任务 code-cbbcc42d：主理的实现这一轮没回报时卡片被收回；把任务改成升级前引擎留下的样子：`ended` 没有 `by`，5 小时前停下，开始后 10 分钟停的。
- `code.resume` 回 resumed: true；新开主理 `code-cbbcc42d-owner-1`（同一 worktree、没有 base），简报开头是目标、已定的计划、固定分支，带「Alcove 重启时这张卡片被收回又派回…先用 git status、git log 看…」。
- 新主理的 `started` 报了现在的 HEAD（head999），基线仍是 base000，审查看 `git diff base000`；墙钟往后挪了停下的 5 小时，没有到时限停住。
- 历史：intake/started → plan/planned → implement/stop → implement/resume → implement/pass → review/clean → deliver/published_no_pr。

## 不该拉起的不拉起

- 已交还（code-d503ac0e）回「The card's coding task is open」；人停的（code-a7485be0，`code.stop` 不带 by）、组织停的（code-4c43a3de，by org）、宿主没接的（code-e0172397，ended refused）都回 resumed: false，原因分别是「The card's coding task ended stopped by the person」「The card's coding task ended stopped by the org」「The card's coding task ended refused」；没有拉起任何执行者。
- 从没有编码任务的卡片 card-7：`code.resume` 照 `code.start` 开工（code-3301e43c，计划从远端默认分支建 worktree），走到交还。

