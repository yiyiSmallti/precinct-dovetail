# 组织 Issue 卡片被收回又派回后，编码任务接着做

`pnpm exec vitest run --config e2e/c.config.ts e2e/c-card-resume.spec.ts`：真实引擎 + 真实宿主线协议，脚本宿主扮演 Alcove daily 边车与两个执行者，照 daily 边车的做法在卡片被收回时发 `code.stop`（`by: "card"`），卡片派回或边车启动时发 `code.resume`；卡片不在这个 bot 手里时，`card.update` 回 `-32602`（宿主的做法）。宿主照 Alcove 的「手」的规则：卡片被收回时它的手跟着关掉，带这张卡片的 `task.launch` 才重新打开；手没开时这张卡片 worktree 上的 `worktree.*` 和 `pr.status` 一律回 `-32030`「not permitted: no worktree … of this plugin in workspace …」。记下每个调用。

## 停在「独立审查」时卡片被收回又派回

- 卡片 card-1 的 `code.start`（direct，带 Issue i1），任务 code-b428c988，worktree `code-b428c988`：主理实现 PASS、提交 c1，第一个审查者 `code-b428c988-review-1` 起了但没回报。
- 卡片被收回（手跟着关掉），边车发 `code.stop { by: "card" }`，紧接着照 onCardAssigned 发 `code.resume`，回 `{"id":"code-b428c988","resumed":true}`；停止只停了原来的 `code-b428c988-owner`、`code-b428c988-review-1`。
- 派回后的调用：task.launch code-b428c988-owner-1 → worktree.restore → task.launch code-b428c988-review-2 → worktree.restore → task.input code-b428c988-owner-1 → worktree.commit → task.launch code-b428c988-review-3 → worktree.restore → worktree.commit → worktree.publish。先起 `code-b428c988-owner-1` 待命（带 cardId，重新打开卡片的手），之后 `worktree.restore` 没有被拒；宿主没有拒过任何 worktree 调用。
- 待命简报：目标、已定的计划、固定分支，「现在在「独立审查」，这一步 Alcove 来做，不用你动手：不改文件、不提交、不切换分支。回一句「待命」…」；没有 `/poteto-mode`。
- 第二个审查者报 ISSUES，修正作为输入交给 `code-b428c988-owner-1`；待命那一轮的回报（「待命」，没有结论）在修正发出之后才到，没有被当成修正的结果，也没有发成通知；修正 PASS 后第三个审查者 PASS，推送交还。
- 卡片：收回期间没有发 cancelled；派回后第一条 `card.update` 是 running、question 为空、note「Alcove 重启后接着做：从「独立审查」继续，worktree 和分支 alcove/code-b428c988 不变，已有的提交都在。」；最后 waiting（compare 页）。
- 历史：intake/started → plan/planned → implement/pass → review/stop → review/resume → review/findings → fix/pass → review/clean → deliver/published_no_pr。
- 边车启动时再问一次：回 `resumed: false`（任务在跑），没有再拉起执行者。

## 停在「交付」（推送时 Alcove 重启）

- 卡片 card-2，任务 code-2028aa5d：审查 PASS 后提交、推送；第一次 `worktree.publish` 在路上时卡片被收回（手关掉），推送的回答到时任务已停，结果丢弃。
- 派回后的调用：task.launch code-2028aa5d-owner-1（没接） → task.launch code-2028aa5d-owner-1 → worktree.commit → worktree.publish。
- 宿主第一次没接待命的主理（「没有设备能做这张卡片：本机离线」）：提交这一步算没做成、留在队列里重试，没有去调 `worktree.commit`；重试时主理待命起来，再提交、推送，宿主没有拒过任何 worktree 调用。
- 历史：intake/started → plan/planned → implement/pass → review/clean → deliver/stop → deliver/resume → deliver/published_no_pr；停在「交还」等 compare 页开 PR。

## 停在「跟进」（PR 已开，不带 Issue 的卡片）

- 卡片 card-3，任务 code-3126196a：PR #11 开了，第一次读 PR 还在跑 CI；这时卡片被收回又派回。
- 派回后排的是唤醒（不进 worktree，不用手）；唤醒到点后的调用：task.launch code-3126196a-owner-1 → pr.status。读 PR 之前先起 `code-3126196a-owner-1` 待命，`pr.status` 没有被拒。
- PR 合并，任务结束，卡片 done 带 PR #11。历史：intake/started → plan/planned → implement/pass → review/clean → deliver/published → follow/pending → follow/stop → follow/resume → follow/merged。

## 升级前就卡住的那张（code-e30e3e5d 的现场）

- 卡片 card-4，任务 code-d47cd9cd：照 12-19 的现场摆好：停在「独立审查」、`relaunch` 还在、队列 restore → launch_review → sync_card、卡在 restore（9 次，「not permitted: no worktree …」）、已告诉人，卡片显示等你；codeStep 仍在排队。
- 新版引擎重试时的调用：task.launch code-d47cd9cd-owner-1 → worktree.restore → task.launch code-d47cd9cd-review-2 → worktree.restore → worktree.commit → worktree.publish。先起主理待命打开卡片的手，restore 一次就成。
- 主 Session 收到「之前一直没做成的一步（restore）这次成了，接着做。」；卡片先转 running（question 清空），最后 waiting（compare 页）；任务不再在等人的列表里。
- 历史：intake/started → plan/planned → implement/pass → review/stop → review/resume → review/clean → deliver/published_no_pr。

## 停在「实现与自检」、按升级前的样子停下（12-18 卡住的那种）

- 卡片 card-5，任务 code-bb17b4c7：主理的实现这一轮没回报时卡片被收回；把任务改成升级前引擎留下的样子：`ended` 没有 `by`，5 小时前停下，开始后 10 分钟停的。
- `code.resume` 回 resumed: true；新开主理 `code-bb17b4c7-owner-1`（同一 worktree、没有 base）就是这一轮实现本身，带 cardId 重新打开卡片的手，不用先待命；简报开头是目标、已定的计划、固定分支，带「Alcove 重启时这张卡片被收回又派回…先用 git status、git log 看…」。
- 新主理的 `started` 报了现在的 HEAD（head999），基线仍是 base000，审查看 `git diff base000`；墙钟往后挪了停下的 5 小时，没有到时限停住；宿主没有拒过任何 worktree 调用。
- 历史：intake/started → plan/planned → implement/stop → implement/resume → implement/pass → review/clean → deliver/published_no_pr。

## 不该拉起的不拉起

- 已交还（code-5615cd91）回「The card's coding task is open」；人停的（code-1793ee72，`code.stop` 不带 by）、组织停的（code-62344d04，by org）、宿主没接的（code-a81a1465，ended refused）都回 resumed: false，原因分别是「The card's coding task ended stopped by the person」「The card's coding task ended stopped by the org」「The card's coding task ended refused」；没有拉起任何执行者。
- 从没有编码任务的卡片 card-10：`code.resume` 照 `code.start` 开工（code-4c757f59，计划从远端默认分支建 worktree），走到交还。

