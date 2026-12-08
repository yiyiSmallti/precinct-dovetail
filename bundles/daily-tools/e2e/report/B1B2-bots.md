# ADR 0012 B1/B2 验收（在 Alcove 端到端跑）

用本分支打出的 daily 包（precinct-daily-0.1.0-alpha.30，含 bots 能力与 card_create，已合入 main 的 I1），在 precinct-alcove feat/bots-b1b2 的 `go test -tags e2e ./e2e/ -run TestBots` 里跑：设备 A 装 daily 做 alpha、beta 两个 bot 的大脑，设备 B 是另一个隔离数据目录的 Alcove，在回环上配对；模型是脚本化的假模型。以下是处理 Codex Review 意见、合入 main 后重跑的报告原文。

## dsh：未安装 · ADR 0012 B1/B2：bot 联系人、各自 SOUL 与记忆、跨设备收发与离线排队、看板卡片

darwin/arm64 · 2026-12-08T02:04:05Z

| 步骤 | 结果 | 说明 |
| --- | --- | --- |
| 启动设备 A（bot 的住处） | PASS |  |
| 首次启动种下第一方 bot「编码」「造 bot」 | PASS | code, maker |
| 在 A 上安装 daily 并握手：它声明 bots 能力，做各个 bot 的大脑 | PASS |  |
| 在 A 上分别给 alpha、beta 发「你好」，各自回复进各自的对话 | PASS |  |
| 两个 bot 的模型请求里各是自己的 SOUL 加 Alcove 底线，不含对方的 SOUL | PASS | alpha 3 次、beta 3 次请求 |
| alpha 用 memory_write 记下暗号；beta 的 memory_read 和所有请求里都查不到，alpha 自己读得到 | PASS | 各 bot 引擎的 SQLite 在各自的 bot 文件夹里 |
| B 用 A 的配对码配对（回环直连）；B 的联系人里出现住处在 A 的 alpha、beta，在线 | PASS | index@设备B(online), code@设备B(online), beta@设备A(online), maker@设备B(online), alpha@设备A(online) |
| 在 B 上给住处在 A 的 alpha 发消息：经 remote.bot.send 到 A，回复经 remote.event 回到 B 的对话 | PASS | 收到你从另一台设备发来的消息。 |
| 在 B 上给住处在 A 的 beta 建卡：卡片落在 A 的看板上（remote.card.create） | PASS | card-621d101836cb |
| A 退出：B 上 alpha 显示离线，B 发的消息排队（状态 queued），不丢 | PASS |  |
| A 重新上线：B 排队的消息送达 A 的 alpha，回复回到 B，消息状态变为 sent，联系人恢复在线 | PASS | 收到你在我离线时排队的消息。 |
| 主人在看板上建卡派给 alpha（绑工作区）：进「待办」列（queued），origin me，深度 1 | PASS | card-b430abc4ca2c |
| 绑工作区的卡片进任务面板（插件 alcove/board，与看板同一份数据） | PASS | 整理周报 · queued |
| alpha 接活：卡片经「进行中」（running）到「等你」（waiting），带上提问 | PASS | 状态 queued → running → waiting · 提问「周报发给谁？」 · 列 waiting |
| alpha 接活时用 card_create 给 beta 派卡：落在「提议」（proposed），origin bot:alpha，深度 2 | PASS | card-2eb38b8e3ab8 |
| 主人在卡片上回答「发给老板」：回答经同一线程到达任务会话，卡片「完成」并带交付物 | PASS | 状态 queued → running → waiting → done · 交付物 text：周报已整理好，按你说的发给老板。 |
| 链深度上限：第三层卡片可建；alpha 再挂第四层，card_create 被拒（-32602，写明最多 3 层），看板上没有这张 | PASS | "{\"error\":\"The card was not created: depth: 卡片链最多 3 层，这张是第 4 层\"}" |
| 主人把 beta 的提议卡片改派给 alpha（非 Index 的 bot）：操作即时返回，卡片改到 alpha、仍在「提议」，看板读写不卡住 | PASS | alpha |
| 定时触发建卡：beta 的 cron「0 * * * *」到点后看板上多一张 origin schedule 的「整点巡检」，派给 beta | PASS | 此前 4 张卡片 · card-df2a0fd44797 |
| 设备全程未起过 dsh 进程 | PASS | 按 Node 启动入口记录 |
| 设备启动过 Index | PASS | 按 Node 启动入口记录 |
