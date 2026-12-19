# 升级后不再有独立审查：老引擎留在审查里的任务自己交付

`pnpm exec vitest run --config e2e/c.config.ts e2e/c-no-review.spec.ts`：真实引擎 + 真实宿主线协议，脚本宿主扮演 Alcove daily 边车与主理执行者，照 Alcove 的「手」的规则：带 cardId 的 `task.launch` 打开卡片的手，卡片被收回时关掉，手没开时 `worktree.*`、`pr.status` 回 `-32030`。宿主一直开着；引擎停下、按老引擎留下的样子写好任务、在同一状态目录上起新引擎（同插件更新），记下每个调用。

## 线上那张：停在「独立审查」、审查修正到上限

- 任务 code-d2d9d17e（卡片 card-1，组织 Issue）：老引擎留下的样子是停在「独立审查」，held「审查修正已到上限 3 轮，审查还报问题」、limit: true，rounds.review 3、reviews 4，审查从 c4 开始；卡片显示等你。
- 新引擎起来后，没有任何人说话，调用：worktree.restore c4 → worktree.commit → worktree.publish；没有起审查者，没有停任何执行者，宿主没有拒过调用。
- 主 Session 收到（不是等你）：「编码任务不再有独立审查。这个任务原来在审查，停着：审查修正已到上限 3 轮，审查还报问题；现在当作实现已通过，照现在的结果交付，合并由你来。」。
- 卡片：新引擎起来后 waiting → waiting，问题换成 compare 页，不再是审查的上限；PR 描述里没有审查；任务不在等人的列表里。
- 历史：intake/started → plan/planned → implement/pass → review/findings → fix/pass → review/findings → fix/pass → review/findings → fix/pass → review/findings → review/pass → deliver/published_no_pr。
- 再起一次引擎（同一状态）：这张任务没有任何调用，也没有再发通知。

## 升级前卡住的那张（code-e30e3e5d 12-19 的现场）

- 任务 code-09f6070f（卡片 card-2）：卡片被收回（手关掉）；老引擎派回后停在「独立审查」，`relaunch` 还在，队列 restore → launch_review → sync_card，卡在 restore（9 次「not permitted: no worktree …」），已告诉人。
- 新引擎起来后的调用：task.launch code-09f6070f-owner-1 → worktree.restore c1 → worktree.commit → worktree.publish。先起 `code-09f6070f-owner-1` 待命（带 cardId，打开卡片的手，简报说现在在「交付」），restore 一次就成；排着的 launch_review 去掉了，没有起审查者，也没有去停一个从没起过的审查者。
- 卡片：running → waiting → waiting；任务不再在等人的列表里。历史：intake/started → plan/planned → implement/pass → review/stop → review/resume → review/pass → deliver/published_no_pr。

## 到时限停着的审查

- 任务 code-fd78387a（卡片 card-3）：老引擎停在「独立审查」，审查者 `code-fd78387a-review-1` 还在跑时到了时限，held deadline。
- 新引擎起来后只有 `task.stop code-fd78387a-review-1`；任务转到「交付」但仍 held deadline，提交、推送挂在 suspended 里，1.5 秒内没有推送，仍在等人的列表里；主 Session 收到「…你回话后照现在的结果交付…」。
- 人在卡片上说「可以，交付吧」后：worktree.restore c1 → worktree.commit → worktree.publish → task.input code-fd78387a-owner。

## 不该动的不动

- 主理自己回 BLOCKED 停在「实现与自检」的 code-b9c2e1cc（「需要你来定」）、已交还的 code-6c107929、人在「独立审查」时停掉的 code-3dea20e8：新引擎起来 1.5 秒内没有任何执行者或 worktree 调用，阶段、停着的原因和历史都没变，没有发「不再有独立审查」的通知。
- 人停掉的那张再派回（`code.resume`）：{"id":"code-3dea20e8","resumed":false,"reason":"The card's coding task ended stopped by the person"}。

## 升级前已交还、开了 PR 的组织 Issue

- 任务 code-0750918a（卡片 card-7）：老引擎留下的是已交还、PR https://git.example/team/app/pulls/7，卡片上的样子没有 review。新引擎起来后没人说话，发了一次 card.update：{"cardId":"card-7","state":"waiting","question":"已开 PR：https://git.example/team/app/pulls/7（分支 fix/nav-collapse）。连廊按分支认领成这个 Issue 的交付单，等评审。","review":true,"deliverable":{"kind":"code","repo":"team/app","branch":"fix/nav-collapse","pr":7,"url":"https://git.example/team/app/pulls/7"}}；没有任何执行者或 worktree 调用，阶段还是交还。
- 再起一次引擎：这张卡片没有再收到 card.update。

