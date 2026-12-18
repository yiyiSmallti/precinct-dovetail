# 编码任务的提交被宿主以 -32032 拒绝

`pnpm exec vitest run --config e2e/c.config.ts e2e/c-commit-refused.spec.ts`：真实引擎 + 真实宿主线协议，脚本宿主扮演 Alcove daily 边车与两个执行者，按脚本对指定的 `worktree.commit` 回 JSON-RPC 错误 `-32032`（消息取 Alcove `worktree.OffBranchError` 的写法），记下每个调用。

## 组织卡片（成员 bot，能力 `worktree`）：实现后的提交被拒

- 宿主声明 `task.local`、`schedule`、`tickets`、`worktree`；卡片 card-1 的 `code.start`（direct，带 Issue i1），任务 code-e351490d，任务分支 `alcove/code-e351490d`。
- 第 1 次 `worktree.commit` 回 `-32032`：「worktree 被切到了分支 alcove/fix/same-site-iframe-embed，不是任务的分支 alcove/code-e351490d：它不是接着任务分支往下做的（任务分支的提交 0a1b2c3d 不在它的历史里）。宿主不替它提交或推送；把要留的提交合进 alcove/code-e351490d，在 worktree 里 git switch alcove/code-e351490d 后再继续」。
- 1 ms 后 `card.update` card-1 → `waiting`：「宿主拒绝提交：worktree 被切到了分支 alcove/fix/same-site-iframe-embed，不是任务的分支 alcove/code-e351490d：它不是接着任务分支往下做的（任务分支的提交 0a1b2c3d 不在它的历史里）。宿主不替它提交或推送；把要留的提交合进 alcove/code-e351490d，在 worktree 里 git switch alcove/code-e351490d 后再继续」。主 Session 收到注入的「编码任务 … 停在「修正」（等你）」。
- 不重试：没有排着的 codeStep，等 1.5 s 仍只有 1 次提交；审查没有开（`task.launch` 只有主理那一次），任务停在「修正」，队列为空。
- 人经 `code.input`（cardId）回话后交给主理（「阶段：修正」，带宿主原话和人的话），之后的提交都成功：`worktree.commit`、`worktree.commit`。
- 调用顺序：task.launch → task.input → worktree.commit（-32032） → task.input → worktree.commit → task.launch → worktree.restore → worktree.commit → worktree.publish；随被拒提交一起丢掉的那轮审查不计数，真正跑的审查是 `code-e351490d-review-1`。
- 历史：intake/started → plan/planned → implement/pass → review/commit_refused → fix/input → fix/pass → review/clean → deliver/published_no_pr；卡片 running → waiting，停在「交还」等 compare 页开 PR。
- 简报：计划（拉起时宿主还没给分支名）写「本地分支固定是 Alcove 建的任务分支（worktree 现在检出的那条）…」并说明「分支：」只是推送用的远端名、本地不建；实现与修正的每一轮写「约束：本地分支固定是 `alcove/code-e351490d`：只在它上面改和提交，不新建、不切换、不删除分支，不分离 HEAD；项目规范要求每个改动单独开分支时，这条任务分支就是那条分支。」；审查者写「不切换分支」。

## 对话里的任务（能力 `code`）：交付前与跟进修复的提交被拒、推送回 off_branch

- 交付前（审查 PASS 后）第 2 次提交被拒：没有推送，任务 review/clean → deliver/commit_refused，停在「修正」；对话收到：「编码任务「同站 iframe 能嵌入」· 停在「修正」 / 宿主拒绝提交：worktree 被切到了分支 alcove/fix/same-site-iframe-embed，不是任务的分支 alcove/code-a628a13d：它不是接着任务分支往下做的（任务分支的提交 0a1b2c3d 不在它的历史里）。宿主不替它提交或推送；把要留的提交合进 alcove/code-a628a13d，在 worktree 里 git switch alcove/code-a628a13d 后再继续」。
- 人回话后主理再交、提交成功、再审一轮，推送回 `off_branch`：照旧的 publish_refused 当场停在「交付」，原因是宿主的 detail；人说再推（`retry`）后推送成功开 PR。
- 跟进：评审意见交主理修，修完第 5 次提交被拒：没有 `publish_update`，停在「跟进修复」，对话收到「停在「跟进修复」」与宿主原话。
- 人回话后交主理（「阶段：跟进修复」，带宿主原话），提交成功、`publish_update` 推到同一分支；PR 合并，任务结束（merged）。
- 提交共 6 次，被拒的第 2、5 次各只调了一次；推送 3 次。
- 历史：intake/started → plan/planned → implement/pass → review/clean → deliver/commit_refused → fix/input → fix/pass → review/clean → deliver/publish_refused → deliver/retry → deliver/published → follow/threads → follow_fix/pass → follow_fix/commit_refused → follow_fix/input → follow_fix/pass → follow_fix/published → follow/merged。

