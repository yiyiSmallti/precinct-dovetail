# alcove/cloister

组织功能的 Alcove 侧（Dovetail SPEC 第 5 节，验收 D4）。需要 Cloister API 1.2（组织工作区登记与设备网关令牌）。包里是一个 Go 边车 `bin/cloister-sidecar*`（源码 `sidecar/`、`internal/`），讲 Alcove 宿主扩展协议 v1，对接 Cloister API v1（precinct-cloister `contracts/v1/api.md`）。本包依赖 `@precinct/daily`：组织 bot 的回合在本机跑时，经 daily 边车的引擎执行。

本插件没有对话视图（不申请 `inbox`）：组织 bot 不直接和用户对话。要让用户看到的东西（bot 消息、云端任务卡片、本机任务确认卡、清除说明、设备获批）经 org link 的 `org.notify` 交给 daily，显示在日常助手的对话里，标题带「组织」；卡片按钮的点击由 daily 经 `org.action` 送回本插件。daily 没连上时这些条目留在状态文件里排队（同一 id 只留最新一份，最多 200 条），连上后按顺序补发。

## 团队本地目录

在新任务的工作区菜单中选择「组织 → 选择团队本地目录…」，核对目录和组织后确认。文件留在本机，使用组织模型和权限。首次关联、会话空闲及工作区关闭时向连廊单向上传，也可在组织工作区设置中点「立即备份」。云端版本冲突时保留本地修改并提示，退出组织、撤销设备和离线超期都不会删除此目录。

备份跳过符号链接、超过 16 MiB 的文件、.git、.env 和部分常见凭据文件。请在确认前检查目录内容。已有的托管副本仍按原规则同步和清理。

## 第一批：已做

| 功能 | 做法 |
| --- | --- |
| 加入组织 | 设置页填服务地址和设备名，点「扫码加入组织」。边车在 `127.0.0.1` 随机端口开一次性回调，用系统浏览器打开 `/v1/access/wecom/authorize?redirect_uri=http://127.0.0.1:<端口>/cb&state=<随机>&mode=qr`；设置页同时显示这个链接，并换成「重新打开登录页」「取消加入」两个按钮。企业微信扫码后回跳到回调，边车调 `POST /v1/access/join`。也接受 `alcove://plugin/@precinct/cloister/join?code=&state=` 深链。链接 10 分钟有效，state 不符就拒绝 |
| 用邀请码加入 | 组织没开企业微信扫码登录（比如只用智能机器人跟成员说话）时，管理员在 Cloister 发一次性邀请码（`POST /v1/admin/invites`，API 1.8.0）。设置页填服务地址和邀请码，点「用邀请码加入」，边车调 `POST /v1/access/join {invite_code, device}`。大小写和空格不要紧；码不对、用过、撤销或过期都是同一句提示。邀请码不存盘，加入后照样等管理员批准 |
| 用加入链接 | 管理员发一个链接 `alcove://plugin/@precinct/cloister/join?server=<服务地址>[&invite=<邀请码>]`，带邀请码就按邀请码加入，不带就走企业微信扫码。在聊天里点开时，Alcove 会把窗口带到前台、打开本插件的页面，链接只是把设置页填好（服务地址先不存），用户确认这是自己组织的地址后点「加入这个组织」才发出加入请求，点「不加入」就丢掉；这样谁发来的链接都不能让设备悄悄加入别的组织。把链接粘贴到设置页的「加入链接」里点「用链接加入」则直接加入（粘贴本身就是用户的意思）。已加入同一个组织时链接什么也不做，已加入别的组织时拒绝。邀请码同样不存盘 |
| 我的其他设备 | 第一台设备用邀请链接加入并批准后，设置页「我的其他设备」列出成员在 Alcove 里配对过、完全信任的其他电脑（`mesh` 能力，`mesh.peers`；Alcove 0.1.58+）。点某台的「加入组织」，本机调 `POST /v1/access/device-enrollments` 为它的 mesh 身份开一个 10 分钟有效的单次登记码，再用 `mesh.send` 发 `{type:"cloister.enroll", server, org_id, enrollment_code}`；那台的边车收到后（`mesh.message`）用 `POST /v1/access/join {enrollment_code, mesh, device}` 加入并直接批准，回 `{ok, device_state}`；已在同一组织回 `already`，已在别的组织拒绝。列表用 `cloister.status` 问每台在线设备是否已在组织里；离线的按钮不可点。登记码不存盘。要 Cloister API 1.15.0 |
| Gitea 账号 | 设备批准后（加入时、每次连上、策略更新时，没有可用的就取；收到 `forge.updated` 时一定重取）调 `POST /v1/access/forge-credential` 拿成员的 Gitea 凭据存进状态文件，设置页显示「Gitea 账号：login」。凭据有两种（Cloister API 1.16.0 的 `kind`）：连廊给成员开的账号是这台设备自己的令牌；成员绑定的自己已有的账号是短期 OAuth 令牌，到期前 5 分钟内用之前先换新的。409 `forge_binding_required` 时设置页写明原因（Gitea 上已有同名账号、授权失效、成员在 Gitea 改过密码等），给出「用我的 Gitea 账号授权」（`POST /v1/access/forge-binding`，在浏览器打开 Gitea 授权页，成员登录自己的账号、在连廊页面上确认，设备随后自己拿到凭据）和「我没有 Gitea 账号，帮我开一个」（`POST /v1/access/forge-account`）；连廊开的账号旁边有「改用我已有的 Gitea 账号」。连廊不要成员的密码，也不重设它。409 `forge_not_ready`/502 一分钟后重试；404（组织还没配 Gitea）和等成员绑定时每 30 分钟再问一次；403 `forge_write_denied`（Gitea 站点只让名单里的账号写，例如 `XJR_HUMAN_WRITE_UIDS`）时设置页说明要请站点管理员放行这个账号，同样每 30 分钟再试。推送代码类 Issue 的分支、替 Alcove 取代码工作区的远端（`onCodeDelivery` 的 `fetch`）、克隆新建的仓库时，远端在这个 Gitea 下就通过 `GIT_CONFIG_*` 环境变量给 git 加上 basic auth 头（不上命令行），别的远端照旧用本机凭据。仓库的写权限由站点上的人在 Gitea 里给，或站点打开连廊的 `CLOISTER_GITEA_GRANT_PROJECT_WRITE` 后按项目成员自动给 |
| 等待审批 | `refresh` 返回 403 `device_pending` 时，每 15 秒再试一次。批准后拿到 org_token |
| org_token | 15 分钟有效。剩不到 1 分钟时用 refresh token 换新（refresh token 每次轮换，先落盘再用）。任何调用遇到 401 就刷新后重试一次。refresh 答 401 `revoked` 时清除（见下）；别的 401（比如上一次刷新的回应丢了，token 已被轮换）只丢掉登录，状态记为 `signed_out`：组织文件夹和没同步的修改留在本机（文件夹只读，钩子不给路由），设置页请用户重新扫码加入。同一成员重新加入同一组织后接着用原来的文件夹、重新取租约；加入别的组织或换了成员时删掉它们。离线宽限期照旧计算 |
| 策略 | `GET /v1/access/policy`（带 `If-None-Match`）。快照的 `rules` 原样写进 Alcove 受保护的 `policy` 设置命名空间顶层（Alcove 在这里读 `executors.local.enabled`），另加 `_snapshot{policy_version, org_id, org_user_id, issued_at}`。写这个命名空间需要 `policy_write` 能力。每次连上事件流以及收到 `policy.updated` 时同步 |
| 事件流 | `GET /v1/access/stream`（SSE），断线后带 `Last-Event-ID` 续上，退避 1 秒起翻倍，上限 30 秒。`policy.updated` 同步策略；`wipe`，以及 `device.state` 为 revoked 或 rejected 时清除本机组织数据；`bot.instance` 刷新实例列表；`bot.turn` 见下；`outbox.message` 经 daily 显示在日常助手的对话里，带按钮的显示成卡片，按钮走 `POST /v1/bot/actions/{id}`，deeplink 按钮按深链处理。`lease.changed`、`task.event` 见第二批 |
| 等待审批 · 获批 | 设置页的状态行显示进度；批准往往要等一阵，获批时另经 daily 告诉用户 |
| bot 实例 | 批准后列出实例，本设备没有就注册成待命实例（`POST /v1/bot/instances`）。设置页「日常助手 · 主力环境」可以在云端和本机之间切换（`.../activate`）：下拉框带 `action: bot_primary`，选中即切换，不等页面底部的「保存」；切好后这一栏写明「已切换并保存」，切不成（比如从本机切走前没能推完 bot 工作区）时报错、选择回到原来的主力。也接受 `alcove://plugin/@precinct/cloister/bot/activate?instance=&force=1` |
| 本机回合 | 本设备是主力环境时，bothost 把 Trigger 打包成 `bot.turn` 发过来。边车经 org link（`daily-org/1`，见下）逐条 `org.deliver` 给 daily 边车。Trigger 改写成 `source: org`（`wecom` 保持不变），`threads[].source` 同步改写，原来源记在 `meta.cloisterSource`，回合 id 记在 `meta.turnId` 和 `channel.address.turnId`。引擎的回复（`org.send`）先恢复 channel 的原来源、去掉这两个地址键，立刻 `POST /v1/bot/outbox`（不带 turn_id），用户马上就能看到。daily 报 `org.turn_done`，或者最后一条投递后 10 分钟内没有报，就带 turn_id 再投一次本回合的全部消息，以此关闭回合；消息 id 保证重复投递无害。回合被切换取消（409），或者本机已不是主力环境（403）时直接丢弃 |
| 退出与清除 | 「退出组织」先调 `POST /v1/access/leave`，再清除本机数据。退出是成员的事，不是这台设备的事：Cloister 会撤销他名下的全部设备，别的设备各自收到 `wipe` 后同样清除。远程 `wipe`、refresh 返回 401 `revoked` 时同样清除。清除的是：成员身份与 refresh token、`policy` 命名空间（写成 null，本机执行恢复默认）、未完成回合、卡片。还没交给 daily 的组织通知直接丢弃；daily 已显示的组织条目由一条 `org.clear` 一次清成不含组织内容的占位（排在队列里，不受 200 条上限影响），随后经 daily 留一条说明。设备不在组织里时也会为这类说明连 daily：否则退出后重启过的边车永远发不出去 |
| 取回退出时的导出 | 组织策略是先导出再销毁时，Cloister 在成员退出后为他留一份个人数据（和 bot 的对话、提醒与记忆），只交给随这次退出被撤销的设备，凭它最后一个没用过的 refresh token（Charter ADR 0004）。所以清除时这一个 token 不丢，记在状态文件的 `exports` 里，其余成员身份照常清掉；被批准过的设备才留，还在等批准的设备在组织里没有数据。之后插件用它调 `POST /v1/access/export`，存成 `<数据目录>/cloister/exports/<导出时间>/export.json`；导出里有 bot 工作区的再调 `/export/workspace` 存成同目录的 `bot-workspace.tar.gz`。目录 0700、文件 0600，先写临时文件再改名，下载断了不会留下半截文件。取回后 token 从状态文件里删掉，并经 daily 留一条说明写明存在哪里（这条说明和清除说明一样不会被后面的清除带走）。导出是退出之后才写的，所以 Cloister 一开始会答 404；而它对"永远不会有"（策略是直接销毁、设备是单独被撤销的）答的也是 404，两者分不出来。做法是从第一次 404 起最多再问 72 小时，间隔 5 秒起翻倍、上限 30 分钟，到期就不再问并删掉 token；答 401 则立刻放弃。边车重启后接着问 |

### org link（daily-org/1）

和 Dovetail 线程约定（Charter `docs/protocols.md` 会补这一节），daily 一侧见 `plugins/alcove/daily`。

- daily 边车监听，每次启动重写 `<Alcove 数据目录>/bot-org/org-link.json`（0600，`{endpoint, token}`）。`bot-org/` 是组织 bot 的工作区，和成员个人的 `bot/` 分开；启动钩子也只认 `bot-org/` 的引擎。本边车每 2 秒看一次这个文件，有就连，文件变了（daily 重启）就重连。
- 首帧是 `org.hello {protocol: "daily-org/1", token}`，紧接着发 `org.primary {active, origin, member?}`。`active` 是实例列表里本设备的实例是否为主力（存进状态文件，重启后列表没取到前沿用），`origin` 是本设备的 bot 实例 id。可选的 `member` 是组织成员 id，用于给同一次组织提醒生成与云端一致的发件箱消息 id。每次刷新实例列表后都再发一次。
- cloister → daily：`org.deliver {trigger, turn_id}` 返回 `{accepted, duplicate}`；`org.primary {active, origin, member?}`；`org.fired {id, at}`；`org.notify {item, issue?}`（Alcove inbox item：`message` 或 `card`，同 id 再发即替换），daily 存好并显示后才应答；bot 消息的 meta 带项目 Issue（云端的「方案暂未就绪」带 `issue_id`，有仓库时还有 `repo`）时附 `issue {id, repo, step?}`，没有 meta 的按消息所在的线程 `issue:<id>` 认 Issue（组织 Index 的回话、连廊的「请评审」「需要修改」），「已接单」另带 `step: "accepted"`，daily 据仓库把它放进接这个仓库的成员 bot 的对话，跟这个 Issue 的收到、方案、结果在一起，没有仓库或没有 bot 接时照旧在日常助手的对话里；`org.clear {keep_prefix}`（清除组织数据时：daily 已显示的组织条目除 id 以 `keep_prefix` 开头的清除说明外，全部换成占位、去掉按钮，并清空组织 bot 的工作区）；`org.replica.flush`（主力要离开本机：daily 让组织 bot 的引擎推完改动后退出，再应答）。
- daily → cloister：`org.project.task.issue-create {title, body}`：成员在对话里发的 `/issue`（daily 只转本人打的字，引擎碰不到）。插件以成员本人的身份新建 Issue，取连廊「新建 Issue」表单的默认值：页面当前打开的项目，负责人是本人（不能派给自己而项目允许待分配时留空），项目绑了仓库就按代码交付到第一个仓库并评审，否则按答复交付；回 `{id, title, project, assignee, kind, repo}`，看板随即刷新。
- daily → cloister：`org.send {message, turn_id}`，送到 Cloister 后才应答，失败时回 -32020 让 daily 重试；`org.turn_done {turn_id}`；`org.action {id, action}`（`org.notify` 卡片上的按钮，不能指向设置页）；`org.replica.push {changes}`；`org.replica.pull {after, limit}` 返回 `{changes, last_seq}`；`org.replica.log.push {offset, events}` 返回 `{ok, length?}`；`org.replica.log.pull {offset, limit}` 返回 `{events, length}`。
- `org.fired` 目前不发：bot 工作区复制以后，云端触发过的一次性提醒会作为删除复制过来，本机的日程副本随之更新。

### bot 工作区复制

组织 bot 的状态（记忆、日程、待办、发件箱等，daily-tools 宿主接口 §4.3）经 Cloister 的 bot 变更流跟着主力走。

- `org.replica.push`：把引擎的行变更改写成变更流的格式（`origin_instance` 填本设备的实例 id，删除不带 `row`），带 bot 租约的 token `POST /v1/sync/bot/changes`。本设备不持有租约时，变更流只收历史表（trigger、decision、memory）的插入，其余作为冲突退回，每条带着它在变更流里的版本：多半是本设备离线期间 bot 被切到了别处，这期间本机做的不采用。插件先重新列一次实例，本设备仍是主力（只是离线太久、租约过期且没人接手）就重新领租约再推一次；否则把冲突连同变更流的版本作为 `restore` 交回 daily，引擎把副本改回去，设置页的日常助手一栏写明几时、哪些表各几处没有采用，直到本设备再当主力。组织不在了（已退出或被清除）就丢弃。
- `org.replica.pull`：`GET /v1/sync/bot/changes?after=&limit=`，原样交回。
- `org.replica.log.push` / `org.replica.log.pull`：主 Session 的会话记录（每个 bot 一份只能在末尾接着写的日志，API 1.6.0）。推送带 bot 租约 `POST /v1/sync/bot/log {lease_token, offset, events}`，回 `{ok: true, length}`。日志长度不等于 `offset`（bot 在别处又接着写了，以那边为准）时 Cloister 回 409 `offset_conflict`，插件回 `{ok: false, length}`，引擎这次运行不再推、下次启动时接过日志。租约冲突时同 `org.replica.push`：本设备仍是主力就重新领租约再推一次，领不到让 daily 稍后重试；bot 已在别处就回 `{ok: false}`。组织不在了也回 `{ok: false}`。读取是 `GET /v1/sync/bot/log?offset=&limit=`，原样交回。
- bot 租约 `bot:<org_user_id>`：bot 切到本设备时，bothost 把租约交给本设备，Cloister 经事件流发 `lease.changed`（带 token），插件记进状态文件；之后随工作区租约每 5 分钟续一次，续不上（过期、被收回）就丢掉 token。租约去了别处也丢掉。
- 切换主力：在设置页把主力从本机切走时，先发 `org.replica.flush`（30 秒为限），失败就不切，提示稍后再试。切到本机时不用做什么：bothost 先让云端的引擎推完改动，daily 收到 `org.primary` true 后拉起引擎追上变更流。
- 本设备离线期间被强制切回云端：以云端为准。本机离线前没推出去的改动、离线期间做的（比如到点自己又发了一遍的提醒），回来后都不采用，本机改回云端的版本，设置页说明。离线前没关的那个回合，切换时已经交给云端重做；离线时写下没发出去的回复，回来后 Cloister 也不收（本设备已不是主力）。
- 在别处切走（API 1.6.0）：从别的设备或企微把主力从本机切走时，bothost 经事件流发 `bot.handover {handover_id, instance_id}`。插件照样发 `org.replica.flush`（1 分钟为限），完成后回 `POST /v1/bot/instances/{id}/handed_over`；失败只记日志，bothost 等不到就照样切换，这时按上一条"离线期间被强制切回云端"处理。

### 已知缺口

- refresh token 存在 `<Alcove 数据目录>/cloister/state.json`（0600），没放进系统凭据库。原因是 Alcove 只给插件凭据引用，`keychain.resolveForRuntime` 还没开放，边车读不回明文。开放后迁过去。

## 第二批：组织工作区、同步与租约、云端任务

| 功能 | 做法 |
| --- | --- |
| 设为组织工作区 | 设置页「组织工作区」列出 Alcove 的工作区（`workspace.list` 加 `onWorkspaceEvent` 跟进）。每个个人工作区一个下拉框：保持个人、设为组织工作区（内部 / 机密 / 公开），或关联云端已有的组织工作区（拉到这个文件夹）。选择不随页面的「保存」生效，要点同一行的危险按钮「转为组织用途」（`mark_apply:<id>`，Alcove 会再确认一次；按钮说明写明退出组织或被移出时会删除这个文件夹本身）。代码工作区不走下拉框，见下面「项目 Issue 本机执行」。新建的用 `PUT /v1/sync/workspaces/{ws}` 登记，id 是 `ws_` 加随机串。设为组织后不能改回个人（架构 4.2）。家目录、它的上级、离磁盘根目录太近的文件夹拒绝设为组织工作区，因为清除时会整个删除 |
| 租约 | 标记或关联后立即为本设备取租约（`/v1/leases/workspace:<ws>/acquire`）。每 5 分钟续一次；离线期间过期了，联网后重新取。别人持有（409）时本机只读，记下持有者。只读落在运行时上：启动钩子给出 `PRECINCT_READ_ONLY=1` 和 `DSH_PERMISSION_MODE=read-only`，由宿主按运行时应用只读限制。运行时只在启动时问一次钩子，所以租约一变（去了云端任务或另一台设备，或回到本机），插件就再调一次 `workspace.attach` 让 Alcove 停掉这个工作区的运行时，下一条消息按新的写入权重新起；重启期间设置页不显示"本机可写"。`lease.changed` 里租约回到本设备（带 token）时自动拉取。**会话层**（Charter ADR 0015，macOS 上非 git 的文件工作区，Alcove 支持时）：本机不持租约时钩子另给 `PRECINCT_LEASE_HOLDER`（另一台设备、云端任务、云端机器人），Alcove 照常让会话在自己的层里写，只是合回文件夹要等写入权，顶栏显示「等写入权」；租约一变也不再重启运行时（`layers.state` 答 `layers: true` 时跳过）。拿回租约后先拉取，再调 `layers.flush` 让 Alcove 按一轮结束的先后合回排队的改动，有合回就推送，新 revision 的 parent 是对方最后提交的那个；同步按钮也是拉取、合回、推送。见 `internal/core/layers.go`。持有租约的工作区有「交出写入权」：先推送，推送成功才 `release`，之后记为 `yielded`，本机不再自动取，直到点「取回写入权」或 Cloister 把租约交回本设备。工作区从 Alcove 移除时同样先推送再释放、不再续租（推送失败时继续续租，等下次再试）。设置页说出持有者：设备名（实例列表里有就用）、「你的另一台设备」、云端任务、云端日常助手 |
| 推送 | 扫描文件夹里的普通文件（符号链接和特殊文件跳过，超过 16 MiB 的跳过并记日志；大小和修改时间没变就沿用上次的摘要），和上次同步的清单比，有变化才提交：`blobs/missing` 分批查缺，逐个 `PUT /v1/sync/blobs/{sha}`（上传前再核一次摘要），再以上次的版本为 parent 提交 revision。工作区关闭时（`onWorkspaceEvent` closed）自动推送 |
| 拉取 | 取 latest revision，比本地新才拉：摘要不同的文件下载、校验后原子替换；本地自上次同步后改过的文件不覆盖，改名为「名字.本机修改-时间.扩展名」留着；新版本里删掉的文件，本地没改过才删 |
| 同步按钮 | 先拉取，持有租约时再推送 |
| 本机运行 | 设为组织工作区时先调 `workspace.attach`（需要 `provider_endpoint`）：Alcove 把本包装进该工作区的 profile，之后只按本包启动钩子给的路由起 dsh，钩子失败、超时或不给路由就拒绝启动，绝不退回个人凭据；文件夹删掉之后才 `workspace.detach`（删除前后都拒绝启动；删不掉就一直挂着，下次启动重试删除）；启动时补 attach。网关令牌另写一份到边车数据目录 `gateway/<工作区>.credentials.yaml`（`PRECINCT_CREDENTIALS_FILE`），换新时改写，运行中的 dsh 自动重载，不必重启。启动钩子（`runtime_launch_hook`）给组织工作区返回 `provider: {route: precinct-gateway, model: auto}`，并注入 `PRECINCT_WORKSPACE_OWNER=org:<org_id>`、`PRECINCT_WORKSPACE_ID`、`PRECINCT_DATA_CLASS`、`PRECINCT_CLOISTER_URL`、`PRECINCT_GATEWAY_URL`、`PRECINCT_GATEWAY_TOKEN`（`POST /v1/access/gateway-token`，1 小时有效，缓存，剩 15 分钟时后台换新）；本机不持租约时加 `PRECINCT_READ_ONLY=1`；拿不到令牌（策略不允许本机运行组织工作区，或连不上）或组织没配网关地址时不给路由（Alcove 因此拒绝启动），并给 `PRECINCT_ORG_BLOCKED=<原因>`。个人工作区只给 `PRECINCT_WORKSPACE_OWNER=personal`。Alcove 只给钩子 3 秒，没有缓存时最多等 2.5 秒 |
| 项目 Issue 本机执行（ADR 0008） | 成员的 bot 为代码类 Issue 选了本机执行者时，引擎的 `task.launch` 带 `project` 经组织链路到本插件，不再发往云端派工。本插件在该仓库的代码工作区里以所有者身份 `task.start`（固定工作区、分支 `issue-<id>[-gN]`、执行者；Alcove 建 `alcove/<分支>` 的 worktree），`task.input`/`task.stop` 转到这个会话。代码工作区在设置页「组织工作区」里设：有代码类 Issue 等着在本机做的仓库，凡是 git remote 里有它的个人工作区（每次刷新页面现读 `git remote -v`），那一行就有危险按钮「设为 <仓库> 的代码工作区」（`code_ws:<工作区>:<仓库>`），点一下、Alcove 原地再确认一次就设好；还没有这样的 clone 时，这一栏写明先 clone 并在 Alcove 里添加为工作区。它挂到本插件、走成员 bot 的网关授权，不与连廊同步，不能改回个人，退出组织、被撤销或离线超期时随组织数据删除（连同没推送的分支和提交），所以保留这一次确认。没有对应时 launch 当场被拒（`accepted: false`，原因写明去设置里设代码工作区），组织的 Index 把这样被拒的 Issue 派单记成 blocked 带这段原因，Issue 留在成员名下、看板显示受阻，设好后重试。拉起失败（拉文件工作区失败、`task.start` 报错或 Alcove 没接，例如取远端基线时 git 鉴权失败）时任务记为 failed，并经 `org.project.local_events` 发一条 `report`（state `blocked`，不是 final）带原因，远端地址里的用户名和令牌换成 `***`；连廊把 Issue 记成受阻、负责人不变，人在看板上「重试或改派」。每轮结束先提交 worktree，再按 `GET /v1/projects/{p}/issues/{id}/branch` 给的分支和 clone 地址用成员本机的 git 凭据推送（`GIT_TERMINAL_PROMPT=0`，凭据不进执行者环境），推送成功后用同一个成员 Gitea 凭据开 PR（作者是成员本人；同一分支已有开着的 PR 就沿用，不重复开，见下面 `code_delivery`），之后报告带 `{kind:"code", repo, branch, pr, url}`（`url` 是 PR）经 `org.project.local_events` 交给 daily，任务面板上是「已开 PR」和「打开 PR」；PR 开不了时报告的正文写明原因、`url` 是 compare 页，面板上写原因，留「开 PR」打开 compare 页手动开。推送失败在任务面板上给「重试推送」。文件类 Issue 在项目的文件工作区里跑：在下拉框里把一个空的普通文件夹（不是 git 仓库）设为该项目的文件工作区，同样挂到本插件；launch 时把项目工作区的最新 revision 只读拉成这份副本并记下基线版本，以所有者身份 `task.start`（不带 worktree）；每轮结束与基线比对，结果的 blob 以成员身份传到 sync，再 `POST /v1/projects/{p}/issues/{id}/file-delivery`（完整清单 + `parent` 基线）提交为待定 revision，报告带 `{kind:"file", paths, revision}` 经同一路径交给 daily；提交失败在任务面板上给「重试提交」。一个文件工作区同时只跑一个没交付完的任务。**会话层**（Charter ADR 0015 决定 7，Alcove 在这个文件夹上开会话层时）：钩子另给 `PRECINCT_LAYER_DELIVER=1`，Alcove 不把会话合回文件夹，文件夹始终是拉下来的基线（记成 LayerFS 的 `main`），执行者在自己的会话层里改；交付时调 `layers.snapshot` 取会话分支的最新提交（Alcove 整份导出到一个目录），以它和基线比对、上传、提交，`parent` 仍是基线，提交编号记在任务上（`layer_commit`）。Issue 回到进行中（评审打回、批准冲突）后在本机重做时，新任务照常先拉最新 revision，再以 `task.start` 的 `layerFrom` 指向这个 Issue 上一次从会话层交付的任务：Alcove 让新会话层从那份会话层的最新提交接着改，开层时把新基线三方合并带入；两边改了同一处、或旧会话层已删时从新基线重新开层（会话记录里有说明），交付的 `parent` 总是新拉的基线。实现 `internal/core/projectlocal.go`、`filelocal.go`，测试 `projectlocal_test.go` |
| 日常 bot 的引擎 | `daily` 插件拉起 bot 引擎（`runtime.ensure`，cwd 是 bot 工作区）时钩子的 ctx 带 `plugin`：本设备获批后，组织成员的 bot 工作区归组织，钩子认领这个运行时（`claim`），给同样的网关路由与变量，令牌来自 `POST /v1/access/bot-gateway-token`（分级 internal，凭据文件 `gateway/daily-bot.credentials.yaml`，和工作区的令牌一起续）；拿不到令牌或组织没配网关时只认领不给路由，Alcove 因此不起引擎，绝不退回个人凭据。设备未获批或已退出时不认领，引擎用成员自己的 API。主力环境切到本机或离开本机、以及退出组织时，`daily` 插件让已连着的引擎退出，下一回合按新路由重起 |
| 组织网关 | Cloister 的启动钩子提供网关地址、令牌和可续期的凭据文件；Alcove 的 `orgCustomEnv` 将它们转换为 Index 和受管运行时使用的 `ALCOVE_CUSTOM_*` 变量，补齐 `/v1` 并设置 `X-Gatehouse-Source: alcove`。本包不再向 dsh profile 安装网关补丁。 |
| 派到云端 | 持有租约的组织工作区下面有任务说明、云端规格和「派到云端」按钮：先推送，再 `POST /v1/tasks`（带 revision 和 lease_token，mandate 为 explicit、范围是这个工作区），租约随之交给任务，本机只读 |
| 任务卡片 | 日常助手的对话里每个任务一张卡片，随 `task.event` 更新（重连后用 `GET /v1/tasks/{id}/events?after=` 补齐）。运行中可「暂停并拉回本机」「取消」，暂停后可「继续在云端运行」；`approval_request` 显示「批准 / 拒绝」，`question` 带选项时每个选项一个按钮。任务暂停或结束后租约回到本机，结果自动拉回文件夹 |
| 保护与撤销 | 退出组织前先推送本机持有的工作区并释放租约。退出、远程 wipe、设备被撤销时删除所有组织工作区文件夹。工作区密钥（随 grant 下发）的 `not_after` 过了还没刷新（离线超过策略的宽限天数）时，同样删除组织工作区文件夹，但保留成员身份，重新联网后可以再关联拉回；设置页状态行事先写明到哪天几点会删，剩不到 1 天时加「【注意】」。删组织工作区文件夹前先调 `layers.purge`：Alcove 停掉这个工作区的所有会话、强制卸掉会话层、删掉 `<数据目录>/layerfs-org/<工作区>` 和 `layers-org/<工作区>`（没合回的改动一并丢弃）；调用失败只记日志，文件夹照删，Alcove 在 `workspace.detach` 时补清 |

### 第二批的已知缺口

- 跨归属复制拦截与审计、`org-tools` 挂载（SPEC 4 的其余部分）还没做。
- 本地文件夹是明文：dsh 要直接读写文件，Alcove 核心不给插件接管工作区文件夹的时机，所以没有做“关闭时加密、打开时解密”。保护方式是上面那张表最后一行：退出、撤销、离线超期时删除。密钥过期后 Alcove 没再启动过的话，文件夹会留到下次启动。
- 任务提的问题没有选项时，卡片上不能直接写字回答。
- bot 工作区变更流还没同步；本机建的日程仍只在本机触发（第一批缺口）。组织工作区的会话见下面「会话仓库」。

## 本机任务（云端 bot 发起，Cloister API 1.3.0；派到云端 1.7.0）

| 环节 | 做法 |
| --- | --- |
| 确认卡 | 事件流上的 `local_task`（`op: launch`）在日常助手的对话里显示一张卡：任务标题、bot 给的任务说明（引擎的 prompt 是 JSON，取 assignment、起因消息和限制）、确认截止时间。本设备每个组织工作区一个「在「名字」里运行」按钮，外加「拒绝」；事件带 `ticket_id` 时，每个本机持有租约的组织工作区还有一个「派到云端（「名字」）」按钮；没有组织工作区时只能拒绝，卡上提示先标一个。所有设备都弹卡，`POST /v1/bot/local-tasks/{id}/answer` 先到先得：别的设备先接下、拒绝或超时，收到 `op: settled` 后卡片关掉；本机回答撞上 409 也一样 |
| 本机运行 | 接下后用 Alcove 的 `session.prompt`（需要 `workspace_session` 能力，alcove#22）在选中的组织工作区里开本插件自己的会话 `task-<task_id>`：工作区按正常路径启动，走组织网关路由，不碰个人凭据；需要批准的操作和提问照常弹在该工作区。首条消息是任务材料加汇报要求，随即上报 `started` |
| 派到云端 | 先同步工作区，再像任务页那样派一个云端任务（`POST /v1/tasks`，带 `ticket_id`，提示词是任务材料），工作区租约交给云端任务、本机只读；然后回答 `accepted` 并带 `cloud_task_id`。Cloister 明确拒绝（4xx：别处先回答了、Ticket 不对）才取消刚派的云端任务，撞上 409 时卡片关掉；没收到答复或服务出错时保留它，卡片上只剩「重试派到云端」，用同一个任务再答一次（重答幂等，期间到达的 `settled` 也会把卡片转成已派到云端）。之后卡片只说已派到云端：暂停、继续、审批和提问都在该云端任务自己的卡片上处理，云端任务的事件由 Cloister 转给引擎（`task.update`），bot 再经企微告诉人；引擎停掉任务（`op: stop`）时由 Cloister 取消云端任务。派出后、回答前边车停了也一样只能重试。卡片因别的设备接下、过期或被撤回而关掉时，取消为它派出的云端任务；这类没有卡片认领的任务记在状态里，取消失败就在每次连上时再试，直到 Cloister 确认取消（或答复任务已结束、不存在） |
| 追问与停止 | `op: input` 作为新消息排进同一会话；`op: stop` 或卡上的「停止」用 `session.cancel` 取消正在跑的回合，并上报 `ended` |
| 结果 | Alcove 在会话空闲时发 `onSessionIdle`：最后一段回答作为最终报告（`report`，`final: true`，`state: ready`）交回；回合出错或运行时退出时上报 `failed`。停掉的任务不再上报 |
| 上报 | worker 事件先进状态文件的队列，按顺序 `POST .../updates`（按事件 id 幂等），失败的留到下一个事件或重连时再发。Cloister 存下后转给引擎（`task.update`）。边车重启时还在跑的任务按中断处理（上报 `failed`），因为 Alcove 的空闲通知已经发不到了 |

已知缺口：一个任务只有一轮。会话第一次空闲就算做完，之后的追问会开新任务（引擎按新的 Assignment 再发 `task.launch`）。worker 不能中途汇报进度，也不能向人提问再接着做，这需要给 worker 一个报告工具（`orchestrator_report`）。任务会话在 Alcove 的工作区视图里看不到，只有审批和提问会弹出来。

## 会话仓库（Charter ADR 0013 S1，Cloister API 1.10.0）

`session_export` 要 Alcove 0.1.13 起才认（更早的 Alcove 会拒装声明了它的包），`alcove.host` 相应写为 `>=0.1.13`。Alcove 授予 `session_export` 时，本机组织工作区（标记的组织工作区、项目代码工作区、项目文件工作区）里的每个会话都上传到连廊的会话仓库；个人工作区的会话 Alcove 不给（-32030），本插件也不会去要。实现在 `internal/sessup`，接线在 `internal/core/sessions.go`。

`code_delivery`（ADR 0011 C5）要 Alcove 0.1.25 起才认，`alcove.host` 因此写为 `>=0.1.25`。组织的 Index 把代码类 Issue 交给编码（组织）后，编码卡片的执行者在本插件管理的仓库工作区里干活，Alcove 提交；推送由 Alcove 通过 `onCodeDelivery` 交给本插件：`publish` 向连廊要这一代的分支（`GET …/issues/{id}/branch`），用成员自己的 git 凭据把那个提交推上去，不强推，远端有本地没有的提交时答 `remote_moved`，推上去之后用同一个成员 Gitea 凭据（设备令牌，与 git 同一个，请求头 `Authorization: token`，只发往凭据所属的 Gitea，不跟随重定向）开 PR：先翻开着的 PR（`GET /api/v1/repos/{owner}/{repo}/pulls?state=open`），同一分支进同一 base 已有开着的就沿用（返工、重推、成员手开的都算），没有才 `POST …/pulls`（head 是 Issue 的分支，base 是连廊给的 base，标题是看板上的 Issue 标题，正文写明对应的组织 Issue，附主理的交付说明；正文里的令牌、URL 里的用户名密码、本机路径先去掉），PR 的作者因此是成员本人，连廊照旧按分支名认领。成功时答 `{ok:true, url, number}`，`url` 是 PR；开不了时（没有凭据、站点策略的 403「Site policy: read-only identity」、网络）分支照样推上去了，答 `{ok:true, url:<compare 页>, detail:<Gitea 的原话>}`，只试一次，不重试。`status` 读这个 Issue 这一代的交付，PR 还没开或连廊还没认领时是 `none`；`review`（2026-12-21）是成员在 Alcove 的 bot 对话卡片上评审这个 Issue 的 PR，不用打开 Gitea：`action:"diff"` 用同一个成员 Gitea 凭据读 PR 的差异（`GET …/pulls/{n}.diff`，超过 512 KB 截断并标 `truncated`），`action:"merge"` 用这个凭据按仓库默认的合并方式合并（`POST …/pulls/{n}/merge`，带交付单记的 head，推了新提交 Gitea 就拒绝；CI 失败或 PR 已结束时不合），连廊收到 webhook 把 Issue 记为完成，`action:"changes"` 把 `text` 经 `POST /v1/projects/{p}/issues/{id}/reviews`（`changes_requested`）交给连廊，和 Gitea 上要求修改一样回到执行的 bot 返工；答 `{op:"review", ok, url, number, state, ci, head, diff?, detail?}`，不成时 `ok:false` 带原因。只认已批准的成员设备，凭据只发往 PR 所在、凭据所属的 Gitea；`fetch` 在编码任务开 worktree 之前替 Alcove 取远端：worktree 从远端默认分支起，而 Alcove 自己的 git 没有组织 Gitea 的凭据。`fetch` 只认已批准的成员设备、本插件管理的仓库工作区，`worktree` 必须就是那个工作区的仓库文件夹（符号链接解开后相同），否则不跑 git 就答 `{ok:false, reason}`；它用 `ls-remote --symref origin HEAD` 认出默认分支，`fetch origin`，再按名字取默认分支（单分支 clone 的 fetch 配置取不到它），三条都带 `GIT_TERMINAL_PROMPT=0` 和上面「Gitea 账号」里只给组织 Gitea 的 basic auth 头（与推送同一条路径：快到期的 OAuth 令牌先换新），答 `{ok:true, branch, sha}`；令牌不进 `.git/config`、文件、日志和回答。实现在 `internal/core/codedelivery.go`、`forgepull.go`，`fetch` 的测试 `codefetch_test.go` 对着一个不带成员凭据就答 401 的 git HTTP 服务跑，开 PR 的测试 `forgepull_test.go` 对着一个替身 Gitea（smart HTTP 加 PR 接口）跑。组织策略 `alcove_bots.member_bots_take_code_issues` 打开时，仓库匹配的代码 Issue 也可以交给成员自己的 bot（它在 bot.json 里写了 `orgIssues.repos`），推送照样经本插件的 `code_delivery`。

| 环节 | 做法 |
| --- | --- |
| 触发 | Alcove 每轮结束、压缩、审批、会话结束时发 `onSessionChanged{workspaceId, sessionId, seq, reason}`；插件启动时用 `sessions.list` 把停着时长出来的补上 |
| 脱敏 | 插件从 `GET /v1/sessions/config` 拿组织会话密钥，每次 `sessions.read` 带上它和策略 `sessions.redaction`、`include_reasoning`；Alcove 在本机先替换已知密钥，再按 Gatehouse 公开规则包打 `{{KIND_hash8}}` 记号，推理默认不传 |
| 游标与待确认段 | 每个会话记连廊确认过的最后一个 seq（`sessions/state.json`）和至多一个待确认段（`sessions/pending/<id>.json`，先落盘再发）。段 id 是 `<会话 id>:<首 seq>-<末 seq>:<正文 sha256>`，待确认段原样重发直到确认，重启也一样 |
| 409 | 连廊回 `offset_conflict` 时列出 offset 之后的段：有一段的 `segment_id` 就是待确认段，视为已写入（回包丢了）；待确认段在本机丢了的情况下，连廊的段按 seq 首尾相接接在游标后、正好到它的长度，就认作本机写的（只有第一个写入设备能写）；其他情况停传这个会话，以连廊为准 |
| 旧连廊 | `GET /v1/health` 的版本低于 1.10.0，或会话接口 404：什么都不传，会话暂存本机，提示行写「会话暂存本机，连廊升级后上传」，每天再探测一次，升级后从游标补传 |
| 提示行 | `sessions.configure` 让 Alcove 在组织工作区的输入框上方写「这个工作区里的会话会上传到连廊（组织）」，后面带待上传条数。策略 `sessions.upload: off` 时不传 |
| 清单 | 首次上传和清单变化时 `PUT /v1/sessions/{id}`：工作区（项目代码与文件工作区写 `alcove:<id>`）、数据分级、任务、执行者、模型、worktree 与分支，插件自己的本机项目任务另带 project/issue/ticket/generation 并记为 `issue-run`。写入方是第一个写的（成员，设备），别的设备 403 时停传 |
| 删除工作区 | 退出、撤销、离线超期删组织工作区文件夹前：先限时把这个工作区的会话推完（10 秒），再删插件存的游标和待确认段（没推上去的条数写进日志），然后才删文件夹（之后 ADR 0015 的 `layers.purge` 也排在删文件夹之前），最后由 Alcove 在 detach 时删它自己的会话账本 |

`PRECINCT_CLOISTER_SESSION_PACE`、`_PROBE`、`_RETRY`（Go 时长，默认 10s、24h、30s）是段与段之间、旧连廊再探测、失败重试的间隔，e2e 用来缩短。

## 目录与状态

- 状态：`<Alcove 数据目录>/cloister/state.json`（0600，整文件原子替换），内容包括服务地址、设备名、成员身份、refresh token、策略版本、事件流游标、本设备实例 id、未完成回合、最近关闭的回合（防重放）、卡片、组织工作区（文件夹、云端 id、数据分级、已同步版本与文件清单、租约 token）、工作区密钥的版本与 not_after、云端任务。数据目录的解析和 daily 边车一致，`ALCOVE_DATA_DIR` 可以改。
- 环境变量：`PRECINCT_CLOISTER_URL` 是默认服务地址（用户没填时用）；`PRECINCT_CLOISTER_BOT_URL` 让 `/v1/bot/*` 和 `/v1/tasks/*` 走另一个地址，`PRECINCT_CLOISTER_SYNC_URL` 让 `/v1/sync/*` 和 `/v1/leases/*` 走另一个地址（测试用，各服务分开部署时）；`PRECINCT_CLOISTER_PENDING_POLL`、`PRECINCT_CLOISTER_TURN_TIMEOUT`、`PRECINCT_CLOISTER_LEASE_RENEW`（Go 时长）用来缩短 e2e。

## 构建与测试

```
plugins/alcove/cloister/build.sh        # bin/：Windows exe、macOS 通用二进制（arm64+amd64）、Linux（只给 e2e）
go test ./plugins/alcove/cloister/...   # 对假 Alcove、假 Cloister、假 daily 边车
```

下面三个对真实的 Cloister 服务跑，由 `e2e/d4-org-plugin.sh` 拉起：它用 precinct-cloister 的 `e2e/serve.ts` 起真实的 access、sync、bothost 和假企微（编排器是替身，不需要 containerd），每个测试一份全新的云，报告写到 `e2e/report/D4-org-plugin.md`。只要一个能建库的 Postgres：`DATABASE_URL=postgres://… e2e/d4-org-plugin.sh`。变量没设时这三个测试跳过。

`internal/core/real_test.go`：加入、批准、策略、实例、本机回合、退出，以及退出后从 Cloister 取回导出（说过的两句话和两条回复都在里面）。读 `CLOISTER_E2E_ACCESS`、`CLOISTER_E2E_BOT`、`CLOISTER_E2E_ADMIN`、`CLOISTER_E2E_USER`。

`internal/core/real_invite_test.go`：管理员发邀请码，编出来的码被拒，手打（小写、带空格）的真码能加入，等批准后连上，邀请码不在状态文件里。要 Cloister API 1.8.0，变量同上。

`internal/core/real_local_test.go` 对真 Cloister 跑本机任务：引擎替身接 bothost 的 daily 宿主端口发起任务，卡片、接下、追问、最终报告回到引擎、拒绝、运行中被停止。另需 `CLOISTER_E2E_DAILY_HOST` 和 `CLOISTER_E2E_SERVICE_TOKEN`。

`internal/core/real_sessions_test.go`：会话仓库，经一个会出故障的代理对真实 sync：旧连廊时暂存、升级后补传，三轮三段、seq 连续、事件与 Alcove 给的一致、用组织密钥脱敏，离线两轮后补传，回包丢失后重发得 duplicate，重启后待确认段原样重发，待确认段丢失时一次 409 后按 seq 认下，结束，个人工作区的会话不传。sync 的 API 低于 1.10.0 时跳过，报告里记为跳过。

`internal/core/real_ws_test.go`：设为组织工作区、推送、启动钩子拿到的网关令牌按 Gatehouse 的方式解析、第二台设备关联后只读、云端任务（审批卡片、结果拉回）；单独撤销一台设备只删它的文件夹；成员退出后他名下每台设备的文件夹都被删，而退出前写的东西已经交到云端。另需 `CLOISTER_E2E_SYNC`、`CLOISTER_E2E_GATEWAY_SECRET`、`CLOISTER_E2E_SERVICE_TOKEN`，`CLOISTER_E2E_TASKS=1` 时跑云端任务（要编排服务和真沙箱，root + containerd，`serve.ts` 不提供）。

### 从 Alcove 创建私有仓库

项目负责人进入「连廊 → 成员与设置 → 创建私有仓库」。系统从项目服务读取本人绑定的 Gitea 身份和协作者信息。设备已有与站点、账号相符的 Gitea 授权时，输入名称即可创建带 README 的 main 分支，并给项目读取账号只读权限。可选授权 CI 与审核账号写入新仓库。站点的 CI 委托和审核器允许范围需要单独配置。

未授权时，按钮打开该站点的 Gitea 建仓页。本人完成建仓及协作者配置后，回到 Alcove 输入仓库名并继续绑定。重试绑定不会修改已有仓库权限。选择专用的空个人工作区后，客户端会克隆仓库并将它关联为组织代码工作区。退出组织会删除该文件夹。
