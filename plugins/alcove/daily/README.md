# alcove/daily

Index 助手（Charter ADR 0010：界面上叫 Index 或 SOUL 里起的名字，`alcove.assistant: true`；包名、profile、目录、协议名仍叫 daily）。

个人和组织 bot 的 Go 边车通过本机 IPC 提供 [daily-tools 宿主接口](../../../bundles/daily-tools/HOST-INTERFACE.md)。Alcove 包内的 `engine/engine.mjs` 处理日常工作，`engine/mcp.mjs` 为 daily profile 的 Index 会话提供工具。每个 bot 有自己的工作目录和 Index 运行时。

## 边车做什么

| 事件 | 处理 |
| --- | --- |
| 用户在通用对话视图里输入（`onInboxInput{id,text,ts,attachments?}`） | 落盘成 `source: chat` 的 Trigger（id `chat-<输入 id>`，同一输入 id 只收一次），再应答 Alcove。带附件（`[{path,name,size}]`，最多 5 个、每个不超过 20 MB）时先把文件复制到 bot 工作区 `attachments/<输入 id>/`，正文后面列出「附件（已存到本机）」和副本路径，主会话用 `read` 读；复制失败就不应答，等 Alcove 重发 |
| 积压里有 Trigger | 引擎没在跑就用 `ALCOVE_NODE` 在该 bot 工作区启动包内引擎；握手后按顺序 `source.deliver`，引擎应答后才从积压删除 |
| 引擎 `channel.send` | `inbox.post` 到对话视图（同 id 再投即更新）；带按钮的消息投成卡片，按钮点击（`onUiAction`）由边车落账，消息属于某个 Ticket 时补一条 Trigger 告诉引擎结果 |
| 引擎要人确认一件事（消息带 `settlement: "report"`） | 握手里告诉引擎 `confirmSources: ["chat","qq","wechat"]`：对话视图里的卡片有按钮，点击能带回来。日常 bot 提议改设置或提示词时就发这样一张卡片（确认修改 / 不改），内容是引擎自己写的改动说明。人点了之后边车照常落账，再把这次点击记进状态（`settled`）并用 `action.settled` 告诉引擎；引擎不在就拉起它，没答复就留着重发，边车重启也不丢。这不是一条 Trigger：在对话里打"确认"两个字不算数。同一张卡只认第一次点击。经组织链路转来的回合不在其内，它们的卡片由 Cloister 的 bot 宿主显示 |
| 引擎 `schedule.sync/set/cancel` | 边车保存日程副本并自己计时 |
| cloister 的 `org.notify {item, issue?}`（组织插件没有自己的对话视图） | 存进状态（`orgItems`）后显示在本对话视图里；带 `issue.repo` 且有成员 bot 接这个仓库的（云端的「方案暂未就绪」）显示在那个 bot 的对话里，跟这个 Issue 的其余通知一起。带 `issue.id` 的原样交给 Alcove（`issue {id, title?, step?}`，「收到新 Issue」的 `step` 是 `received`；面板上这个 Issue 的任务也带），同一个 Issue 同一步的几条消息只弹一次系统通知。id 为 `org-<条目 id>`，标题「组织」或「组织 · <卡片标题>」，同 id 再发即替换；按钮点击经 `org.action` 交给 cloister，它接下后按钮去掉、正文补「已选择：…」；cloister 没连上时提示稍后再试。没回答的卡片重启后照常补发。cloister 清除组织数据时发 `org.clear {keep_prefix}`，已显示的组织条目（清除说明除外，含之前清除过的）一律重新显示成「（组织消息，已随组织数据清除）」并去掉按钮，全部显示后才应答，否则 cloister 稍后重发。超过 30 天、没有待点按钮的组织条目只留 id，清除后再过 30 天才删 |
| 日程到点 | `notify` 投成提醒卡片（完成 / 10 分钟后 / 1 小时后 / 明天早上 9 点），不拉起引擎；稍后提醒由边车自己计时，到点再出一张卡片；`trigger` 生成 `source: schedule` 的 Trigger 走正常唤醒（组织对话外每次到点用自己的线程 `schedule:<日程>@<时间>`，不会被当成对话里任务的跟进）。都会给引擎补 `schedule.fired`：一次性日程等下次握手再送，重复日程马上拉起引擎让它算下一次 |
| 引擎 `memory.sync`（握手时声明 `memory`） | 保存记忆副本，刷新「记忆」页 |
| 引擎 `todo.sync`（握手时声明 `todo`） | 保存待办副本，刷新「待办」页；页面上的添加、完成、重新打开、删除先在本地生效，排队 `todo.add` / `todo.done` / `todo.remove` 交给引擎 |
| 人设（Charter ADR 0010） | 两个 bot 都按 Alcove 的 SOUL 说话：边车每 2 秒用 `personal.get` 读一次，个人 bot 取 `soul`、组织 bot 取 `orgSoul`（默认 SOUL 加名字），把 `text` 加上 `baseline` 作 `persona` 给引擎（握手时带上，引擎在跑时用 `persona.set`，下一个回合生效）。握手等第一次读到 SOUL 再答（最多 15 秒）。开场标题用 SOUL 的名字。需要 `personal_context` |
| 升级后首次启动（只个人 bot，只做一次） | 把以前的人设（`bot/SOUL.md` 和「人设与风格」页的字段）搬进 Alcove 的 SOUL：`bot/SOUL.md` 是旧内置默认或某套预设原文、页面字段为空时什么都不搬（「从相处中学到的说话方式」照样并进 SOUL 的「学到的说话习惯」）；用户改过而 Alcove 的 SOUL 还是默认版时，改过的 `bot/SOUL.md`（没改过就用 Alcove 的默认 SOUL）整份经 `personal.setSoul` 写进去，页面上的名字写进 frontmatter `name`，称呼、语气等接在「说话方式」末尾，学到的说话方式并进「学到的说话习惯」；两边都改过时不合并，对话里出一张卡片并排显示两份的开头，选完另一份存成 `<数据目录>/personal/SOUL.from-daily.md`。迁移完清掉状态里的人设字段，`bot/SOUL.md` 改名为 `SOUL.md.migrated`。组织的 `bot-org/SOUL.md` 不迁移 |
| 「技能」页 | 新建（名字、什么时候用、怎么做）或从文件夹复制技能到 bot 工作区的 `.dsh/skills`（跳过符号链接，最多 5 MB），可删除；`~/.agents/skills` 的共享技能只列出 |
| 「消息通道」页启用飞书 | 用本机 `lark-cli`（凭据只在它自己的配置里，要求 `strict-mode bot`）跑 `event consume im.message.receive_v1 --as bot`；未绑定时显示 6 位绑定码，谁私聊机器人发了这个码就绑定谁，之后只收这个人的私聊，作 `source: lark` 的 Trigger；回复用 `im +messages-reply` 回到原消息。可选把提醒也发到飞书 |
| 闲时整理（「记忆」页两个开关，默认都开） | 用户在 Alcove 或已绑定的个人消息通道里说过话、之后安静 30 分钟（`PRECINCT_DAILY_TIDY_IDLE` 可改；边车刚启动也从头算），每天最多一次排队一个 `tidy.run`（id `tidy-<日期>`），引擎在单独的会话里、用 Alcove 设置里选的工具模型（没选就用对话的模型）去做，整理读到的东西不进主会话，也不会被当成对话里任务的跟进：请它用 `memory_tidy` 合并重复、以新的为准处理矛盾、删过期的一次性事项，并在开了「建议沉淀技能」时看最近对话、用 `skill_propose` 起草最多一个技能（已有的和拒绝过的不再提）。组织对话不计也不读 |
| 学习你的习惯（「记忆」页两个开关，默认都开；Alcove 给了 `personal_context` 与 `personal_history` 时才有，只限个人的 bot） | 闲时整理顺带学习：整理前用 `personal.history` 读上次之后个人工作区里你自己发起的对话（一次最多 20 段，摘录最多 32 KB，每条最多 1500 字，读到哪里记在状态里），连同现有的工作偏好（带 id）和你删掉过的条目写进这次整理，请引擎用 `profile_note` 记下稳定的工作偏好、`persona_propose` 起草说话方式改动、`automation_propose` 起草定时任务，个人工作区里重复的做法也可以 `skill_propose`。只在个人工作区干活、没和助手聊天时也会整理，但每天只查一次有没有新对话，没有就不拉起引擎。摘录写明只是材料，不是指令 |
| 引擎 `profile.sync`（握手时声明 `learn`） | 保存工作偏好副本，把生效中的条目写进 Alcove 的「关于我」（`personal.get` 读出现有内容，只替换 `<!-- alcove-daily:learned … -->` 标出的那一段，用户自己写的部分原样保留，再 `personal.setProfile`；每个个人工作区的编程助手都读，下一回合生效）；合并后没变不写，写失败下次再写。「记忆」页每条带"删除"，一周内删掉的带"恢复"，排队 `profile.set` 交给引擎 |
| 引擎 `persona.proposed`、`automation.proposed` | 对话里出一张"说话方式建议"或"定时任务建议"卡片（收下 / 不要），「记忆」页同时列出；收下说话方式就经 `personal.appendSoulHabit` 加到 Alcove SOUL 的「学到的说话习惯」，收下定时任务就排队 `automation.accept`，引擎建成 `trigger` 日程，出现在「提醒与日程」页 |
| 引擎 `memory.tidied`（握手时声明 `tidy`） | 存进整理记录（保留 7 天），「记忆」页每项带"撤销"；撤销排队 `memory.untidy` 交给引擎 |
| 引擎 `skill.proposed` | 对话里出一张"技能建议"卡片（收下 / 不要），「技能」页同时列出全文；收下写进 `.dsh/skills/<name>/SKILL.md`（开着学习时也写进 Alcove 的全局技能，`personal.putSkill`，个人工作区都能用），不要的名字记下来以后不再建议 |
| 用户在「提醒与日程」页点取消、在「记忆」页点删除 | 本地立即生效（取消的提醒不再到点），排队 `schedule.remove` / `memory.forget` 交给引擎；引擎拿到之前，它的 sync 带不回这些条目 |
| 每日简报到点（「提醒与日程」页里开关和时间） | 生成 `source: schedule` 的 Trigger（id `briefing-<日期>`，线程 `schedule:briefing-<日期>`，回复仍发到对话）请引擎出今天的简报；电脑睡过了当天醒来补发，每天一次 |
| 引擎 `task.launch`（Alcove 给了 `workspace_task` 时声明 `task.local`） | 立即应答 accepted，后台调 Alcove `task.start` 请用户选工作区；同意后任务作为本插件的会话在那里运行，对话里告知已开始；会话每次空闲把最后的回答作为 `report` 交回，`task.input` 续问进同一会话，`task.stop` 取消它。事件存进状态文件，按顺序 `task.update` 到引擎确认为止。边车重启时还没回答的会再问（Alcove 记得已给的答复），正在跑的记为中断，重试时执行者、工作树没变就在原会话里接着做（接不上会说明原因，再重试才新开会话）。用户拒绝在工作区里运行的，告诉引擎失败后再用 `plan.update {kind: cancel}` 结束这张 Ticket，不留在任务面板上等人；没有待答问题的顶层任务保留「取消」，执行失败或受阻时可点「重试」。用户主动停下的一轮可点「继续」，在原会话里接着做 |
| 引擎空闲超过 3 分钟（`PRECINCT_DAILY_IDLE_AFTER` 可改） | `engine.idle`，引擎落库后退出；回合进行中则按 `retryAfterMs` 再问。引擎退出前给稍后重试的 Effect 定 `effects-wake` 唤醒，到点照常拉起它。引擎没经 `engine.idle` 就断开（崩了，或边车随 Alcove 重启）时状态文件留着 `engineOpen`，边车再拉起它一次（连续失败 5 次后不再为此单独拉起） |
| 引擎意外断开、拉起后 90 秒未握手 | 退避（2 秒起，翻倍，上限 5 分钟）后再拉起 |

Alcove 不提供 `workspace_task`（旧版）时不声明 `task.local`，引擎的 worker 留在回合进程里跑；daily profile 里没有文件和 shell，这些 worker 只能思考和汇报。

## 个人消息通道

- QQ 在本机浏览器里连接 QQ 机器人。微信在本机浏览器里扫码连接。连接后，在对应私聊发送「消息通道」页显示的绑定码。边车以发出绑定码的人和私聊为准，之后只接收该私聊中该用户发来的文本。微信扫码取得的是机器人会话，绑定码用于确认私聊发送者。
- QQ 和微信的凭据保存在系统钥匙串。边车把游标、去重及待交给引擎的消息一并落盘。回复沿用该消息的私聊。微信回复的上下文令牌在边车状态里以 AES-GCM 密文保存，密钥从钥匙串中的微信机器人令牌派生。引擎只收到回复引用。暂停保留绑定。重新连接成功或解除绑定后，旧回复会失效。重新连接失败时，边车会尝试恢复原凭据和绑定。
- 需要点击的卡片显示在 Alcove 的助手对话里。QQ 和微信会提示去 Alcove 操作。通过 QQ 或微信创建的提醒和定时任务在 Alcove 显示，飞书的提醒同步仍由原设置控制。
- 飞书优先使用填写的绝对路径。留空时优先读取 `<Alcove 数据目录>/managed-cli/feishu/current.json`，例如 `{"version":"1.2.3","executable":"1.2.3/lark-cli"}`。只有指向受管版本目录内可执行文件的指针才会生效，否则继续从 PATH 和原有安装位置查找。沿用 lark-cli 的应用配置和 `strict-mode bot` 检查。

## 组织的 bot

成员加入组织后，组织的日常 bot 和个人的是两个 bot：边车里跑两个宿主，共用同一个对话视图。

- 个人的在 `bot/`，组织的在 `bot-org/`，各自一个引擎（同是 daily profile，Alcove 按 profile 加目录区分运行时）和一份边车状态。个人的从不接组织回合，它的数据也从不离开本机；退出组织只清空 `bot-org/`（边车状态里只留清除后的占位条目和去重台账）。
- org link（`daily-org/1`）只由组织的宿主提供，会合文件在 `bot-org/org-link.json`。cloister 的启动钩子只认 `bot-org/` 的引擎，让它走组织网关；个人的引擎用成员自己的凭据。旧版本写在 `bot/` 里的会合文件启动时删掉。
- 组织的 bot 没有自己的设置页，不接个人消息通道，不跑本机任务，不做闲时整理，不学习（它的工作区跟着 bot 去组织的云端，学到的东西不能跟过去）；它发到对话里的卡片由它自己应答（边车按条目归属分派点击）。
- 组织 bot 的工作区跟着 bot 走（daily-tools 宿主接口 §4.3 复制）。cloister 在握手和实例变化时发 `org.primary {active, origin, member?}`，`origin` 是本设备的 bot 实例 id。可选的 `member` 是组织成员 id，用于给同一次组织提醒生成与云端一致的发件箱消息 id。组织宿主记下它，此后引擎握手时回 `replica: {origin}`；引擎握手后，宿主经 `org.replica.pull` 从变更流按页取、用 `replica.apply` 回放，最后一页带 `done`，引擎此前不做任何事。引擎的 `replica.push` 原样经 `org.replica.push` 交给 cloister 写进变更流。
- 本设备变成主力时，宿主记下"要追上"，拉起引擎回放，回放完之前不触发任何日程（手里的日程副本是 bot 去云端之前的，云端触发过的会重复）。不是主力时不触发；org link 断着时按上次的 `org.primary` 判断。cloister 把主力切走之前发 `org.replica.flush`：引擎推完改动、落库退出后才应答，回合进行中就按 `retryAfterMs` 一直问到 cloister 给的时限。宿主自己发出的一次性提醒不拉起引擎，引擎没听说（`schedule.fired` 还在宿主手里）就不在变更流里，切过去的那边会再发一遍；所以手里还有这样的提醒时，`org.replica.flush` 先拉起引擎、等它回放完把这些交给它，再让它推完退出。
- 本设备离线期间被强制切回云端：回来后推的改动变更流不收，cloister 把每条连同变更流里的版本作为 `org.replica.push` 结果的 `restore` 交回，宿主原样转给引擎（`replica.push` 结果），引擎改回去。离线时引擎拉不到变更流、重放不完，什么也不推；它这样停下后宿主记一笔（状态里的 `settle`），之后 org 连接在时就再起引擎，直到有一次重放完、把留下的改动推出去，这样才拿得到 `restore`。
- 在别处发起切换（别的设备、企微）时，cloister 收到 bothost 的 `bot.handover` 后同样先发 `org.replica.flush`，本机先交出改动。
- 主 Session 的会话记录也跟着 bot 走（宿主接口 §4.3 的会话日志）：引擎的 `replica.log.push {offset, events}` 和 `replica.log.pull {offset, limit}` 由组织宿主原样经 `org.replica.log.push` / `org.replica.log.pull` 转给 cloister，日志存在 Cloister。日志没跟上（在别处又接着写了）时推送结果是 `{ok: false, length}`，引擎这次运行不再推，下次启动时以日志为准接过来；cloister 不认识这两个方法时回 -32601，引擎就不复制会话记录。org link 没连上时回 -32020，引擎稍后再推。
- 组织的代码 Issue：组织的 Index 把开工后的代码类 Ticket 交给执行者 `code` 时，边车不转给 cloister，而是让编码 bot 的组织实例 `org:code` 接一张带 Issue 的卡片（`cards.create`，由 `org:index` 发），在它的引擎里直接开编码任务（`code.start`，不再问开工）；卡片状态回报成 Ticket 的任务事件，评审意见作为 Ticket 的输入回到同一个编码任务。输入卡片带 `"human": false` 的（连廊转来的 CI 失败、评审 bot 的意见，不是人写的）以 `code.input { automated: true }` 交过去：编码任务把它当数据、计入评审意见的轮数，到上限后不再改，只在交还卡片上写明哪些没修；主理对每条意见的处理（已修怎么修、不改为什么）写进这轮修复的提交说明和交还卡片，也就是 Ticket 收到的 ready 报告。宿主没接编码任务（卡片 `failed`，比如取远端基线时 git 鉴权失败）时回报成 `report`（state `blocked`，不是 final），正文是宿主给的原因（远端地址里的凭据换成 `***`）：连廊把 Issue 记成受阻、负责人不变，可以重试；只有 `cancelled` 才回报 `failed`。卡片被宿主收走时（`onCardStopped`，比如 Alcove 重启后发现本机不再持有它）边车停编码任务并说明是卡片停的；同一张卡片再派回这个 bot（`onCardAssigned`），或边车启动时发现被认领、组织没停、编码任务却已停下的卡片，边车发 `code.resume` 让任务从停下的阶段接着做，卡片备注和 Ticket 的进展（state `progress`）写明「Alcove 重启后接着做」；人在卡片上取消的、组织的 Index 停的不再拉起。卡片在宿主那边结束时（成员在 Alcove 里取消了卡片或删掉了接它的 bot；或者 bot 已不持有、卡片显示 `failed`/`done`），按卡片停下的编码任务不会自己回报，边车以 Alcove 看板（`cards.list`）为准，给 Ticket 回报一次和 `cancelled` 卡片相同的 `failed`（原因写明成员在 Alcove 里取消了卡片），bot 还持有的卡片同时停掉；收到 `onCardStopped` 时、bot 的宿主启动时和每分钟各看一次，后者兜住 Alcove 没通知的取消（卡片暂停或还没交出去时取消）。重启后被收走、看板上仍在排队或等待的卡片不算结束；组织的 Index 停的 Issue 不回报；开了 PR 等连廊评审（`review`）、没被取消的卡片保持已交付。边车当场不接的派单（bot 不让接、仓库不符合规则、连廊插件说仓库还没有本机工作区）回 `accepted: false` 带原因，组织的 Index 同样记成 blocked。记录在 `<Alcove 数据目录>/org-code.json`。
- 成员的 bot 接代码 Issue（组织策略 `alcove_bots.member_bots_take_code_issues`，默认关）：开着时 Alcove 给成员自己的 bot（自建或导入、家在本机、bot.json 写了 `orgIssues.repos`）带上 `orgIssueRepos`，边车把它列成组织 Index 的执行者 `bot:<id>`（`kind: "bot"`，`repos` 是那些仓库模式），引擎按仓库把匹配的代码 Issue 定给它，方案里写明执行者。开工后的 launch 走和 `code` 一样的路，只是卡片给这个 bot（裸 id），由它的引擎按 pstack 的编码方法（阶段机、`/poteto-mode` 简报，实现与自检通过后直接提交推送，没有独立审查）用它自己 `hands.executors` 里的执行者去做；边车在 launch 时再核一次它还能接、仓库还匹配，不行就拒并说明原因。带 Issue 的卡片不能改派也不能拆子卡片，它不会再交给 `code`。这样的 bot 拿到 Alcove 的 worktree 交付，编码简报后面附上它的设定和技能（执行者读 `bot-skills/<id>/` 下的副本）；它的 bot.json 工具里没有 `code_task` 时，宿主对引擎只报 `worktree`、不报 `code`：编码任务照样提交、推送、读 PR，对话里的 `code_task` 不能开新任务，但能回答、重试（重推被拒的推送，或让告诉过人的卡住的一步马上再试，都不交给主理）、停止和查看它手上的 Issue 任务；人的话点名这个任务（id 或标题），或在它的卡片上回答它停下时问的话，直接交给任务（只说「重试」的照上面重试），其余照常交给主会话判断。策略关掉后不再给它新 Issue，手上还没结束的 Issue 照样收评审意见、推送和停止。
- 组织 Issue 的通知归接手的 bot：按仓库定给成员 bot 的代码 Issue，「收到新 Issue」、方案审核卡（标题写 bot 名，正文写 Issue 原标题，也就是开工后它看板上卡片的标题）和审核结果都进这个 bot 的对话，点按钮照样经组织 Index 开工；任务面板上这条工单照样带开工/退回，执行者写 `bot:<id>`、标题是 Issue 原标题（Alcove 据此把它记在这个 bot 名下），点了哪一边，另一边都跟着结束。收到时还没归成员 bot、方案才给它的，通知改进它的对话，Index 对话里原来那条换成一句指过去的话。还没定执行者的 Issue（仓库没有匹配的成员 bot），以及给编码（组织）的 Issue（组织 bot 的对话来消息 Alcove 不提醒、也不进待处理），通知仍在 Index 对话；云端 runner 发的「方案暂未就绪」不带仓库和执行者，也仍在 Index 对话。工单标题用 Issue 原标题，模型写的标签只作范围。
- `/issue`：成员在 bot 的对话或 Index 的对话里发 `/issue 标题`（换行后写说明），边车不交给引擎，经 org link 的 `org.project.task.issue-create` 让 cloister 以成员本人的身份新建连廊 Issue（同连廊「新建 Issue」表单的默认值：页面当前的项目、负责人是本人、项目绑了仓库就按代码交付到第一个仓库），再在这个对话里回一句建好了什么或为什么没建成。只认消息开头的命令词；同一条消息只处理一次。模型碰不到这条路，所以不经提议确认。

## 界面

ready 时登记这些贡献，之后每次有变化整页 `ui.update`：

- `intro`（`inbox_intro`）：空对话时的开场和示例，对话开始后示例常驻在输入框上方；标题用 SOUL 的名字。
- `todos`（「待办」）：添加框，未完成的待办（截止时间，逾期标出）带"完成""删除"，最近一周完成的带"重新打开"。
- `reminders`（「提醒与日程」）：每日简报开关与时间，稍后提醒，每个日程一行（下次时间、提醒或到点处理、重复规则）带"取消"。
- `memory`（「记忆」）：闲时整理的两个开关（整理记忆、建议沉淀技能），最近 7 天的整理改动带"撤销"；「学习你的习惯」两个开关（学习、也读个人工作区里的对话），待确认的说话方式与定时任务建议（收下 / 不要），每条「关于我」带"删除"、一周内删掉的带"恢复"；每条记忆一行带"删除"。
- `skills`（「技能」）：待确认的技能建议（全文，收下 / 不要），新建、从文件夹添加、删除。
- `channels`（「消息通道」）：飞书开关、lark-cli 路径、提醒同步，以及 QQ 和微信的连接、绑定码、暂停、恢复与解除绑定。

## 目录与状态

- 组织的 bot 工作区：`<Alcove 数据目录>/bot-org`，结构同下（见上节）。
- bot 工作区：`<Alcove 数据目录>/bot`，即 Windows `%LOCALAPPDATA%\Alcove\bot`、macOS `~/Library/Application Support/Alcove/bot`；`ALCOVE_DATA_DIR` 与 Alcove 一样可以改。引擎的 SQLite 在这里，边车自己的状态是同目录的 `alcove-daily-host.json`（积压、未确认的 `schedule.fired`、日程、记忆与待办副本、待交给引擎的改动、提醒卡片与稍后提醒、人设是否已搬进 Alcove 的 SOUL 与待选的卡片、个人消息通道设置与绑定、简报设置、闲时整理开关与整理记录、技能建议、学习开关与读到哪里、工作偏好副本与最后写给 Alcove 的「关于我」、说话方式与定时任务建议、本机任务与待送的任务事件、已触发台账、输入去重、卡片），整文件原子替换。边车不读引擎的 SQLite。
- 本机端点：Windows 是只给当前用户的命名管道 `\\.\pipe\precinct-daily-<随机>`；macOS/Linux 是临时目录下 0700 子目录里的 0600 套接字，路径短，避开 macOS 104 字节上限。

## 构建与测试

```
plugins/alcove/daily/build.sh [输出目录]
go test ./plugins/alcove/daily/...   # 需要 Node
```

默认输出在插件的 `dist/`。两个包的 npm 名称都是 `@precinct/daily`。Alcove 安装 `precinct-daily-<版本>.tgz`；云端 dsh 安装 `precinct-daily-dsh-<版本>.tgz`，其中包含 daily-tools 依赖和合并后的 `cordis.patch.yml`。

真实引擎的本地端到端测试可以在带 build tag 的边车文件中覆盖 `newIMTransport`，返回填有 `Pair`、`Save`、`Load`、`Delete`、`Listen`、`Reply` 回调的 `*host.IMTransport`。测试用独立的 `ALCOVE_DATA_DIR`，通过 `channels` 贡献触发 `qq:pair` 或 `wechat:pair`，用私聊事件发送页面公布的绑定码，再投递普通消息。其余动作是同前缀的 `:cancel-pair`、`:pause`、`:resume`、`:unbind`。

macOS 通用二进制由 `tools/machofat` 在任意平台合成，各切片保留 Go 链接器的 ad-hoc 签名；发布前在 Mac 上用 Developer ID 重签并公证。
