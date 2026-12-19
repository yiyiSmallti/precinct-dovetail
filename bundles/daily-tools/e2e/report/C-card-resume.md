# 组织 Issue 卡片被收回又派回后，编码任务接着做

`pnpm exec vitest run --config e2e/c.config.ts e2e/c-card-resume.spec.ts`：真实引擎 + 真实宿主线协议，脚本宿主扮演 Alcove daily 边车与主理执行者，照 daily 边车的做法在卡片被收回时发 `code.stop`（`by: "card"`），卡片派回或边车启动时发 `code.resume`；卡片不在这个 bot 手里时，`card.update` 回 `-32602`（宿主的做法）。宿主照 Alcove 的「手」的规则：卡片被收回时它的手跟着关掉，带这张卡片的 `task.launch` 才重新打开；手没开时这张卡片 worktree 上的 `worktree.*` 和 `pr.status` 一律回 `-32030`「not permitted: no worktree … of this plugin in workspace …」。记下每个调用。

## 升级前停在「独立审查」时卡片被收回又派回

- 卡片 card-1 的 `code.start`（direct，带 Issue i1），任务 code-304bdbf9，worktree `code-304bdbf9`：主理实现这一轮还没回报时卡片被收回（手跟着关掉），边车发 `code.stop { by: "card" }`；把任务改成升级前的引擎留下的样子：停在「独立审查」（主理 PASS、提交 c1、审查从 c1 开始，`reviewer`、`sameModel`、`rounds.reviews` 都在）。
- 照 onCardAssigned 发 `code.resume`，回 `{"id":"code-304bdbf9","resumed":true}`。之后的调用：task.launch code-304bdbf9-owner-1 → worktree.restore → worktree.commit → worktree.publish。没有起审查者；先起 `code-304bdbf9-owner-1` 待命（带 cardId，重新打开卡片的手），`worktree.restore` 回到 c1 没有被拒。
- 待命简报：目标、已定的计划、固定分支，「现在在「交付」，这一步 Alcove 来做，不用你动手：不改文件、不提交、不切换分支。回一句「待命」…」；没有 `/poteto-mode`；待命的回报（没有结论）没有停下任务，也没有发成通知。
- 宿主说放回了改动：主 Session 收到「升级前的审查者在 worktree 里改了东西；审查本该只读，已恢复到审查前的提交。」（不是等你）；PR 描述里没有审查。
- 卡片：收回期间没有发 cancelled；派回后第一条 `card.update` 带 note「Alcove 重启后接着做：从「交付」继续，worktree 和分支 alcove/code-304bdbf9 不变，已有的提交都在。」（waiting，这里推送很快，它和推送的结果一起到）；最后 waiting（compare 页）。
- 历史：intake/started → plan/planned → implement/pass → review/stop → deliver/resume → deliver/published_no_pr。
- 边车启动时再问一次：回 `resumed: false`（任务在跑），没有再拉起执行者。

## 停在「交付」（推送时 Alcove 重启）

- 卡片 card-2，任务 code-3cefa6a8：主理实现 PASS 后提交、推送；第一次 `worktree.publish` 在路上时卡片被收回（手关掉），推送的回答到时任务已停，结果丢弃。
- 派回后的调用：task.launch code-3cefa6a8-owner-1（没接） → task.launch code-3cefa6a8-owner-1 → worktree.commit → worktree.publish。
- 宿主第一次没接待命的主理（「没有设备能做这张卡片：本机离线」）：提交这一步算没做成、留在队列里重试，没有去调 `worktree.commit`；重试时主理待命起来，再提交、推送，宿主没有拒过任何 worktree 调用。
- 历史：intake/started → plan/planned → implement/pass → deliver/stop → deliver/resume → deliver/published_no_pr；停在「交还」等 compare 页开 PR。

## 停在「跟进」（PR 已开，不带 Issue 的卡片）

- 卡片 card-3，任务 code-697b0f4c：PR #11 开了，第一次读 PR 还在跑 CI；这时卡片被收回又派回。
- 派回后排的是唤醒（不进 worktree，不用手）；唤醒到点后的调用：task.launch code-697b0f4c-owner-1 → pr.status。读 PR 之前先起 `code-697b0f4c-owner-1` 待命，`pr.status` 没有被拒。
- PR 合并，任务结束，卡片 done 带 PR #11。历史：intake/started → plan/planned → implement/pass → deliver/published → follow/pending → follow/stop → follow/resume → follow/merged。

## 停在「实现与自检」、按升级前的样子停下（12-18 卡住的那种）

- 卡片 card-5，任务 code-958eff1d：主理的实现这一轮没回报时卡片被收回；把任务改成升级前引擎留下的样子：`ended` 没有 `by`，5 小时前停下，开始后 10 分钟停的。
- `code.resume` 回 resumed: true；新开主理 `code-958eff1d-owner-1`（同一 worktree、没有 base）就是这一轮实现本身，带 cardId 重新打开卡片的手，不用先待命；简报开头是目标、已定的计划、固定分支，带「Alcove 重启时这张卡片被收回又派回…先用 git status、git log 看…」。
- 新主理的 `started` 报了现在的 HEAD（head999），基线仍是 base000；墙钟往后挪了停下的 5 小时，没有到时限停住；实现 PASS 后提交、推送；宿主没有拒过任何 worktree 调用。
- 历史：intake/started → plan/planned → implement/stop → implement/resume → implement/pass → deliver/published_no_pr。

## 不该拉起的不拉起

- 已交还（code-4fc94c35）回「The card's coding task is open」；人停的（code-aaf64f3b，`code.stop` 不带 by）、组织停的（code-a998b2ba，by org）、宿主没接的（code-d5863e05，ended refused）都回 resumed: false，原因分别是「The card's coding task ended stopped by the person」「The card's coding task ended stopped by the org」「The card's coding task ended refused」；没有拉起任何执行者。
- 从没有编码任务的卡片 card-10：`code.resume` 照 `code.start` 开工（code-9d93dbfa，计划从远端默认分支建 worktree），走到交还。

