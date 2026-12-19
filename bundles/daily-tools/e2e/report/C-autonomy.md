# 编码任务少等人：可自愈的情况自己接着走

`pnpm exec vitest run --config e2e/c.config.ts e2e/c-autonomy.spec.ts`：真实引擎 + 真实宿主线协议，脚本宿主扮演 Alcove daily 边车与主理执行者（Claude Code），按脚本让主理会话中断、不给结论或收不到输入，让提交失败或挂住；时限用 `DAILY_CODE_LIMITS` 缩成秒级，到点由脚本宿主按引擎设的时间发 `schedule.fired`。记下每个调用。

## A 宿主侧失败卡住的时间不算时限

- DAILY_CODE_LIMITS taskMs=1500：任务 code-738f884c 实现 PASS 后第一次 `worktree.commit` 失败（「hand call: device 本机 unreachable」），退避 5 秒重试；其间时限 `code-wake:code-738f884c:deadline` 到点（2026-12-19T14:00:41.090Z），任务没有挂起，仍在等提交重试（推送排在提交后面）。
- 重试成功后时钟往后挪了 5910 ms（卡住 2026-12-19T14:00:38.624Z 到提交成功），重新设了时限（at = clockFrom + 1.5 s + 1 s）；之后推送，停在「交还」。历史：intake/started → plan/planned → implement/pass → deliver/published_no_pr。

## B 卡片不被失败的队首挡住

- DAILY_CODE_LIMITS taskMs=1500、progressMs=1：任务 code-9ea809df 的第一次提交挂住 3.5 秒；其间时限到点，任务挂起「整个任务已超过 0 小时，最近 0 小时没有新进展」，队列是 commit → sync_card。
- 提交失败（第 1 次）后 1 ms 卡片 card-b 就显示 waiting 和「整个任务已超过 0 小时，最近 0 小时没有新进展」，排在后面的 sync_card 被这次直接发送取代；这时提交一次也没成，队列只剩 commit。以前卡片要等提交成功才更新，宿主一直失败就一直停在旧状态。

## B 卡住时状态变了：卡片当场显示，卡住的那一步退避不重来

- 任务 code-00eefa47：开始时设时限的 `schedule.set` 被宿主拒了一次（「timers: store is busy」），这一步等 5 秒后重试；主理 0.8 秒后交来计划，任务进「实现与自检」。
- 卡片 card-b2 在计划到后 1 ms 显示 running（直接 `card.update`），队列里没有为它排同步（队列：arm_deadline → send_implement）。
- 卡住的那一步在第一次失败后 5950 ms 才再试（退避没有重来），实现那一轮在它成了以后才交给主理；之后照常走到「交还」。

## C 主理会话中断 / 没给结论 / 输入送不到

- 任务 code-5c10bd8e：调用 launch -owner（claude-code） → input -owner → launch -owner-1（claude-code） → input -owner-1 → commit → publish → input -owner-1（没送到） → launch -owner-2（claude-code） → commit → publish。
- 实现这一轮主理会话失败（exit 137）→ 同一 worktree 新开 `-owner-1`（没有 base），简报带目标、已定的计划和「上一轮的会话中断了：…先用 git status、git log 看…」；它的回报没有结论 → 补问一次（「上一轮的回报最后没有给出结论。不用重做，照实补一段最后的回报。」），补上 PASS 后照常交付。
- 交还后评审意见经卡片回来（`code.input`），跟进修复这一轮 `task.input` 送不到（会话不在了）→ 新开 `-owner-2`，简报带这句话。三条「自动接续」，没有「等你」。历史：intake/started → plan/planned → implement/pass → deliver/published_no_pr → handback/input → follow_fix/pass → follow_fix/published_no_pr。
- 另一个任务 code-c2dd4cfd：实现时主理会话中断两次 → 第二次停下等人：「主理执行者的任务失败了：claude 进程退出（exit 137）；已在同一个 worktree 重开过一次主理会话」。
- 第三个任务 code-0ccb13c4：主理会话中断，新会话宿主第一次没接（「没有设备能做这张卡片：本机离线」）→ 发「自动接续」，5.8 秒后用新 id 再开成功，接着做完。调用：launch -owner（claude-code） → input -owner → launch -owner-1（claude-code，没接） → launch -owner-2（claude-code） → commit → publish。

## D 到时限仍在推进就延长

- DAILY_CODE_LIMITS taskMs=1000、extendMs=1000、extensions=2、progressMs=60000：任务 code-302709d9 计划完成后主理一直在实现（没回报）。
- 时限 wake 依次设在开始后 2000 / 3000 / 4000 ms：前两次到点时最近一分钟里有推进（计划完成），各自动延长一次并发「延长时限」通知；第三次延长用完，挂起「整个任务已超过 0 小时，自动延长过 2 次」。

## D 到时限时最近没有推进

- progressMs=1：任务 code-ed9c9657 到第一次时限时窗口里没有推进 → 不延长，挂起「整个任务已超过 0 小时，最近 0 小时没有新进展」。

## C 改计划时主理会话中断

- 任务 code-bb0ec91a（不是直接做，有开工门）：计划出来后人说「分支改成 fix/nav-menu，计划里加上 375px 下的截图对比」，改计划那一轮主理会话失败（exit 137）。
- 调用：launch -owner（claude-code） → input -owner → launch -owner-1（claude-code）。新会话 `code-bb0ec91a-owner-1` 没有 base（同一个 worktree），简报带目标、已定的计划和「按主人的意见改计划…主人说：> 分支改成 fix/nav-menu，计划里加上 375px 下的截图对比」，改完回到开工门；一条「自动接续」通知。

## C 宿主还没应答，主理会话就没了

- 任务 code-9386750b：实现那一轮的 `task.input` 还没得到应答，宿主先报会话失败（「『设备乙』不再能做这张卡片：组织策略只允许在本人同账号的设备上跑 bot（alcove_bots.devices: own）」），随后才答「已送达」。调用：launch -owner（claude-code） → input -owner → launch -owner-1（claude-code） → commit → publish：这一轮由新会话 `-owner-1` 接着做到交付，一条「自动接续」，没有「等你」。以前「已送达」把这一轮当成交出去了，任务停在「实现与自检」、队列空着，谁也不知道。
- 任务 code-7e35d74c：改计划那一轮同样没了，人说的「计划里加上 375px 下的截图对比」在新会话的简报里，改完回到开工门。
- 任务 code-998715e1：新会话在宿主应答前也没了（没有设备能接）→ 停下，卡片 waiting「主理执行者的任务失败了：Alcove 没有开始这个任务：没有设备能做这张卡片：设备乙：组织策略只允许在本人同账号的设备上跑 bot（alcove_bots.devices: own）；已在同一个 worktree 重开过一次主理会话」；人回「策略改回来了，接着做」后再开 `-owner-2` 带着这句话做完。调用：launch -owner（claude-code） → input -owner → launch -owner-1（claude-code） → launch -owner-2（claude-code） → commit → publish。

