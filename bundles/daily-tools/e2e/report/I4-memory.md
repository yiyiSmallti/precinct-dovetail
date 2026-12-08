# ADR 0010 I4 记忆四层验收（在 Alcove 端到端跑）

本分支改了 daily 引擎（记忆表加 pinned/scope/updated_at 与全文索引、history 往事索引、diary、每步运行时上下文、history_search/history_read、memory.edit、history.forget）和 daily 宿主（记忆页常记、搜索、编辑、添加、日记、忘掉这一天）。验收用本分支打出的 precinct-daily-0.1.0-alpha.30，在 precinct-alcove feat/index-i4-memory 的 `go test -tags e2e ./e2e/ -run 'TestMemory$'` 里跑，Index 运行时取 precinct-index feat/index-i4-memory。模型是脚本化的假模型。

处理 Codex 意见后重打包，TestMemory、TestDailyTidy、TestDailyManage 重跑通过，下面是重跑的报告。

本仓库内另跑：`go test -p 2 ./plugins/alcove/daily/... ./sdk/alcove-plugin-go/...` 通过；vitest 的 daily-host、daily-memory、daily-read、architecture-boundaries、effects、runtime、tools、sources、model-surface、prompts、index、store 通过（model-surface 的主会话字符预算从 69 200 调到 71 000，因为新加了两个工具）。

第三轮（把 PR「剩余风险」里的问题修掉）之后重跑：TestMemory 多了「导出」一步，TestDaily*、TestConversation、TestCustomEndpointEffort 回归一起跑（Index 分支已 rebase 到 main），全部通过。下面是最后一次的报告。

第十一轮（修 dsh 记忆上下文放在 Policy 后导致的 CI 失败；Codex 两条 P2：dsh 接手时共享前缀里忘掉那天的消息去掉原文、忘掉那天时撤掉还没写进引擎的新记忆）之后重打包，daily-tools 全量 vitest（1142）通过，TestMemory、TestPersonal、TestDailyTidy、TestDailyManage 重跑通过，下面是这次的报告。

## dsh：未安装 · ADR 0010 I4：记忆四层——记住的事进运行时上下文、常记、往事检索、忘掉这一天

darwin/arm64 · 2026-12-08T19:13:25Z

| 步骤 | 结果 | 说明 |
| --- | --- | --- |
| 安装 daily 并握手 | PASS |  |
| 主人说「记住我周三下午不开会」：主会话调用 memory_write，记忆页出现这条，来源是 Alcove 对话 | PASS |  |
| 之后问相关的事（「下周三下午能约个会吗」）：请求的运行时上下文（历史之后的 system-reminder）里「可能相关的记忆」有这条，回答据此给出 | PASS | # 你记得的事和今天的安排 （来自你的记忆库，每一步都会更新；更早的对话用 history_search 查，更多记忆用 memory_read 查） ## 可能相关的记忆 - 周三下午：我周三下午不开会（记于 12-08） ## 今天 2026-12-08 周二 11:13 |
| 问无关的事：运行时上下文里没有这条（按话题挑，不是全塞），但有「今天」一块（日期、日程、待办） | PASS | # 你记得的事和今天的安排 （来自你的记忆库，每一步都会更新；更早的对话用 history_search 查，更多记忆用 memory_read 查） ## 今天 2026-12-08 周二 11:13 |
| 在记忆页把这条改成「……（固定）」并打开常记：引擎写新的一条、旧的忘掉（页面上换了 id），之后无关的请求也在「常记」里带着它 | PASS | # 你记得的事和今天的安排 （来自你的记忆库，每一步都会更新；更早的对话用 history_search 查，更多记忆用 memory_read 查） ## 常记 - 周三下午：我周三下午不开会（固定）（记于 12-08） ## 今天 2026-12-08 周二 11:13 |
| 记忆页「导出」：下载文件夹里多一个 Markdown 文件，有常记（这条）、记忆、关于我和日记（今天），页面写明导出到哪 | PASS | # 记忆导出 导出于 2026-12-08 11:13。 ## 常记 - **周三下午**：我周三下午不开会（固定）（记于 2026-12-08） ## 记忆 - 无 ## 关于我 - 无 ## 日记 ### 2026-12-08 这天有 16 条对话，还没整理成摘要。 |
| 问「上个月我们聊的那个报价」：主会话用 history_search（关键词「报价」、since 40 天前），结果带原话和 ref，回答引用原话 | PASS | {"hits":[{"ref":"orchestrator-7690638d3a7345939a7e25f333e48547#40","at":"2026-12-08T19:13:28.027Z","source":"Alcove","role":"主人","text":"[Alcove · 12-08 11:13 · trigger_id chat-m-6]\n上个月我们聊的那个报价是多少"},{"ref":"orchestrator-7690638d3a7345939a7… |
| 记忆页的「日记」列出今天（还没整理成摘要时显示消息条数），带「忘掉这一天」 | PASS |  |
| 点「忘掉这一天」：记忆页里今天的日记和今天记下的记忆都没了；主会话日志追加 context/forget | PASS | /private/var/folders/gn/wvr5dzpd4hs7hl3v5gh9mcj00000gn/T/ae2275370095/data/bot/.alcove-index/sessions/orchestrator-7690638d3a7345939a7e25f333e48547/events.jsonl |
| 忘掉之后再查：history_search 查不到；这一轮发给模型的每个请求（历史、运行时上下文）里都没有那天的原话和记忆，只有一行「这段已按主人要求忘掉」 | PASS | {"hits":[{"ref":"orchestrator-7690638d3a7345939a7e25f333e48547#51","at":"2026-12-08T19:13:28.135Z","source":"Alcove","role":"主人","text":"[Alcove · 12-08 11:13 ·… |
| 强杀 Index 运行时后再说一句：新进程恢复出的上下文里同样没有那一天 | PASS | 进程 [2924] → [2934] |
| 设备全程未起过 dsh 进程 | PASS | 按 Node 启动入口记录 |
| 设备启动过 Index | PASS | 按 Node 启动入口记录 |
