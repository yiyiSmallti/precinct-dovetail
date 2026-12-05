# 修过的缺陷与性质测试（property tests）

这份清单把 precinct-dovetail 历史上修过的缺陷逐条列出（Go 模块、registry、SDK、`plugins/alcove/{cloister,daily,dovetail}`、`bundles/daily-tools`），并记下哪些已经写成性质测试、是否做过“回退验证”。

- **性质测试**：不是重放当年那一个输入，而是用随机输入、随机交错或随机操作序列，对照一个不变量或参考模型检查同一类缺陷。
- **回退验证**：临时把修复的生产代码改回去（`git apply -R` 或手工改回关键行），确认性质测试失败并记下缩小后的反例；再恢复代码，确认测试通过。下表的“回退验证”一栏只记实际跑过的。

## 怎么跑

```sh
# Go（pgregory.net/rapid）；竞态相关的性质要带 -race
go test -race ./registry/... ./sdk/alcove-plugin-go/... \
  ./plugins/alcove/cloister/internal/core ./plugins/alcove/daily/internal/host ./plugins/alcove/dovetail/sidecar \
  -run 'TestProp_'
# 本地跑时加 -rapid.nofailfile，就不会留下 testdata/rapid

# TypeScript（fast-check，devDependency 只加在 bundles/daily-tools）
cd bundles/daily-tools && pnpm test        # 或 npx vitest run tests/*.prop.spec.ts
```

命名约定：
- Go 的性质测试都叫 `TestProp_*`，放在 `*_prop_test.go` 里。
- TS 的文件名是 `*.prop.spec.ts`，不是 `*.prop.test.ts`。原因是 vitest 的 include 只认 `tests/**/*.spec.ts`，而本轮不改测试配置。
- 每个测试上方的注释用 `[Bxx]` 标出它覆盖的缺陷编号；第三轮写的测试注释用第二节原来的 `[Nxx 提交号]`，对应关系见下表。

## 一、已写性质测试（全部在 main 上，全部做过回退验证）

| id | 来源 | 缺陷（修复前的错误行为） | 性质测试 | 回退验证 |
|---|---|---|---|---|
| B01 | 3b81959 | `owner/repo`、`npm:` 等非 registry 依赖能通过 lint | `registry/pkgfile/pkgfile_prop_test.go` `TestProp_LintDependencySpecs` | 是：`dependency a = "a/a"` 未报告 |
| B02 | f757fb4 | optionalDependencies / peerDependencies 不检查 | 同上 | 是：`peer dependency a = "file:../a"` 未报告 |
| B03 | 3d9a797 | 允许 `prepare` 脚本 | `TestProp_LintBannedHooks` | 是：`scripts.prepare` 未报告 |
| B04 | 3d9a797 | 接受绝对、盘符、反斜杠或 `..` 形式的 sidecar 路径 | `TestProp_LintSidecarPaths` | 是：sidecar `"/a"` 被接受 |
| B05 | e00c143 | 打包后 sidecar 和可执行文件仍是 0644 | `TestProp_MarkExecutablesSidecars` | 是（手工改回：MarkExecutables 不做事）：`package/a` 是 644，应为 755 |
| B06 | 3b81959 | `@acme/tool` 和 `acme-tool` 展平后共用同一个存储文件 | `registry/index/index_prop_test.go` `TestProp_IndexAddNeverSharesFiles` | 是：先发布 `@acme/tool@1.0.0`，再发布 `acme-tool@1.0.0` 也被接受 |
| B07 | 5868ceb | 验签只用已知字段重建载荷，新签名方加的字段会让验签失败 | `TestProp_IndexUnknownFieldsSignedAndKept` | 是：plugins 里有 1 个未知字段就验签失败 |
| B08 | c7da3c3 | 保存未改动的索引时丢掉或重排了原始 plugins，镜像不能原样过验签 | 同上 | 是：镜像出来的 index.json 与源不一致 |
| B09 | 3d9a797 | `.tgz.sig` 的格式（JSON，签的是 domain+hex）与 Alcove 不一致 | `registry/signing/signing_prop_test.go` `TestProp_PackageSignatureFormat` | 是（手工改回签 domain+hex）：签名不是对原始摘要签的 |
| B10 | 3b81959 | keygen 会覆盖已有的 .key | `TestProp_GenerateKeyIsExclusive` | 是（改回 O_TRUNC）：已有的密钥文件被覆盖 |
| B11 | f757fb4 | mirror 时，展平后同名的包互相覆盖 | `registry/cli/main_prop_test.go` `TestProp_MirrorNeverOverwritesAnotherPackage` | 是：`[@a/b-c a-b-c]` 镜像成功、没有报错 |
| B12 | b1fc218 (#50) | 本机任务的面板按钮 id 用 `run:`/`cloud:`，Alcove 拒收 | `plugins/alcove/cloister/internal/core/core_prop_test.go` `TestProp_PanelActionIDsValidAndRoundTrip` | 是（手工改回：panelActionID 原样返回）：面板上是 `run:0` |
| B13 | a64a25a | 通知队列里同一 id 的条目只该留最新一条 | `TestProp_NoticeQueueMatchesModel` | 是（手工改回：同 id 全保留）：队列 15 条，模型 13 条 |
| B14 | ffd060c | 队列超过 200 条时会把 org.clear 一起丢掉 | 同上 | 是（手工改回：不区分类型丢最旧的）：队列里已有 194 条再收 7 条，第 8 条应是 `<clear>`，实际是 `q9` |
| B15 | bdb9b54 | 清除组织数据时，还没交给 daily 的组织通知没有丢弃 | 同上 | 是（手工改回：全保留）：队列 4 条，模型 3 条 |
| B16 | c51c7dc (#49) | `org.turn_done` 先于 pump 计数最后一次投递到达时，回合一直不关，只能等 10 分钟超时 | `TestProp_TurnClosesWhateverDoneTiming`（-race） | 是（对 turns.go 做 `git apply -R`）：`done-before-answer [true]` 的回合 2 秒内没关（已投递 1/1） |
| B17 | 49daa3f (#29) | 多处同时刷新设置页时，先生成的旧页面可能后到，盖掉新页面 | `TestProp_SettingsPageEndsAtLatestState`（-race） | 是（手工去掉 uiMu）：延迟为 `[2 1 0 0]` 时宿主停在旧页面 |
| B18 | 2e695b4 | SKILL.md 的 description 不加引号：含 `": "`、`#` 时 YAML 读不出来，本地读取又会剥掉引号 | `plugins/alcove/daily/internal/host/host_prop_test.go` `TestProp_SkillDescriptionRoundTrip` | 是（对 skills.go 做 `git apply -R`）：description `":"` 写成 `::`，YAML 读不出 |
| B19 | 33c9a4d | onInboxInput 还没落盘就先确认，存盘失败时输入丢失 | `TestProp_InputAckedOnlyOnceStored` | 是（手工改回：忽略存盘错误）：`in-0` 存盘失败却被确认 |
| B20 | 33c9a4d | SDK：紧跟 ready 帧到达的请求被当成“hello not received”拒掉 | `sdk/alcove-plugin-go/plugin_prop_test.go` `TestProp_RequestsBehindHelloWaitForHandshake`（-race） | 是（手工改回 `default:` 立即拒绝）：ready 耗时 110µs、hello 后 82µs 发出的 launchHook 收到 -32603 |
| B21 | b5c8d9f | 市场：旧的刷新结果晚到时盖掉新地址 | `plugins/alcove/dovetail/sidecar/market_prop_test.go` `TestProp_MarketShowsLatestIndexAddress`（-race） | 是（手工去掉 gen 检查）：地址序列 `[bad B bad]` 跑完后停在 B。rapid 报告缩小过程不稳定，因为反例靠时序复现 |
| B22 | 5868ceb | 市场：切换到新地址失败后仍列着旧源的目录，点安装会从旧源下载 | 同上 | 是（手工改回：失败时保留 src/ix）：`[A bad]` 跑完后仍列出 A 的目录。缩小过程同样受时序影响 |
| B23 | 81ec39f | Windows 上 stateDir 等配置只认 POSIX 绝对路径，`C:\…` 被拒 | `bundles/daily-tools/tests/deployment.prop.spec.ts` | 是（win32 改回 `/^\//`）：反例 `"\\"` |
| B24 | 986ba8f | Windows 绝对路径的判断与 `path.win32.isAbsolute` 不一致（`\…`、`//…`） | 同上 | 是（改回旧的 win32 正则）：反例 `"//"` |
| B25 | 699392a | 重复日程从上一次发生的时刻取时间；被夏令时顺延过一次之后，后面每天都停在顺延后的时间 | `bundles/daily-tools/tests/recurrence.prop.spec.ts` | 是（改为从上一次取时间），跑了两次都失败：`[America/New_York 2026-03-07, 02:00]`、`[Europe/London 2026-03-28, 01:00]` |
| B26 | 37670bc | `instant()`：UTC 以东的时区里，跳过的时刻顺延用错了偏移；重复出现的时刻取成了后一个 | 同上 | 是（改回旧的三步迭代），跑了三次都失败：`[Pacific/Auckland 2026-09-26, 02:00]`、`[Europe/London 2026-03-28, 01:00]` |

### 第二轮补写（B27–B41，同一分支上的新提交）

“回退验证”一栏同上，只记实际跑过的；日志在会话的草稿目录，命令见本文开头。

| 编号 | 来源 | 缺陷 | 测试 | 回退验证 |
|---|---|---|---|---|
| B27 | 43102a4（原 N04） | 飞书通道关掉或重启后，已读到的事件仍进 backlog | `plugins/alcove/daily/internal/host/lark_prop_test.go` `TestProp_LarkEventsOnlyWhileOn`：随机开关、换消费者、事件（是否本人、重复 id），对照模型 | 是。去掉 On/ctx 判断：关掉后仍收 `[lark-m1]`；只去掉 ctx 判断：同样失败 |
| B28 | 7d5da5e、8c32f37（原 N05） | 飞书回复/提醒发给了不是当前绑定的会话 | 同文件 `TestProp_LarkSendsOnlyToBoundChatWhileOn`：假 lark-cli 记录调用，随机开关/绑定/目标/回复或推送 | 是。7d5da5e：未绑定时 `sent`；8c32f37：`bound=oc_b target=oc_a` 没被拒 |
| B29 | 7eb5e62、c31eaef（原 N06） | 飞书关闭后 larkSend/larkPush 仍发出 | 同上 | 是。两处 `!on` 分别去掉，都失败 |
| B30 | 8a0a246、2ace95d（原 N19） | 日程变更、卡片、点击没存好就确认；未回答的卡片过期；待确认发生次的 ledger 被清 | `engine_prop_test.go` `TestProp_EngineChangesAckedOnlyOnceStored`（随机 schedule.set/cancel、channel.send 卡片、点击，随机磁盘写失败，对照内存与盘上状态）、`TestProp_SaveKeepsWhatIsStillLive` | 是。schedule.set/cancel 回滚、卡片存盘检查、点击回滚、卡片保留、ledger 保留，五处分别改回，都失败 |
| B31 | 33c9a4d（原 N18） | 提醒还没显示成功就被丢掉 | `notice_prop_test.go` `TestProp_NoticesKeptUntilShown`：每条提醒随机失败若干次 | 是。失败后不 `continue`：`shown 0 times` |
| B32 | d2352e1（原 N11） | org.clear 不重发已清的组织条目，也不保留旧 id | `orgitems_prop_test.go` `TestProp_OrgClearRepostsEveryItem`：随机条目（旧/新、有无按钮、清除通知前缀），随机在第 k 条重发时失败 | 是。恢复“跳过已清条目”：`reposted [] want [it0]`；恢复旧的清理规则：同样失败 |
| B33 | c31eaef（原 N07） | 导入技能丢了脚本的可执行位 | 同文件 `TestProp_CopyTreeKeepsExecBit` | 是。`SKILL.md -rw------- want -rwx------` |
| B34 | 2e695b4、201bab0、cbcb7cd、d99b531（原 N12–N14） | task.stop 取消失败不能重试；停止后才启动的会话不取消；task.input 不按 inputId 去重、失败时不报错；追问与取消不串行 | `tasks_prop_test.go` `TestProp_LocalTaskInputsAndStops`：假 Alcove（启动等应答、追问/取消随机失败与延迟），随机追问/停止，部分并发 | 是。五处分别改回都失败；cbcb7cd 的报错和 d99b531 的串行依赖并发时序，rapid 缩小时提示 flaky |
| B35 | c29014f（原 N15 一部分） | 任务在 ask 记下会话前就结束，结果丢失 | `manage_prop_test.go` `TestProp_EarlyTaskEndIsReported` | 是。去掉 early 暂存：`events [T:started] want T:r1` |
| B36 | c29014f（原 N15 一部分） | 设置页的旧快照会盖新的 | 同文件 `TestProp_PageUpdatesEndAtLatestView`：随机投递延迟 | 是。改回 `go h.cfg.Changed(v)`：投递重叠 |
| B37 | fa8c022 #58（原 N41） | relay 或线程仍待处理时 quiesce 放行 | `bundles/daily-tools/tests/quiesce.prop.spec.ts`：随机交错 relay、投递、回合结束、idle，再 quiesce；说空闲后不应再有投递 | 是（第三轮加强）。现在在 quiesce 之前就看：还有消息排在线程队列里或在线程的 Eval 里，就要求 quiesce 回答“不空闲”，不再靠 quiesce 之后的下游效果；操作里加了“另一个会话的消息”（不是工单的追问，所以要等 Eval）。去掉线程 pending 判断：反例 `[["aside","settle"]]`；去掉 relay 判断：反例 `[["relay"]]`。（第三轮先提交的版本把“已存、没有 Decision”的消息都算作未完成，其中包括已交给工单的追问，在 main 上偶发失败，回退结果也因此不可信；已改成现在的判断并重新做了两项回退） |
| B38 | fa8c022 #58（原 N41） | host task 的 transcript not found 时抛错 | 同文件：随机 “not found” 写法与其他错误 | 是。去掉 catch：`session "" not found` 抛出 |
| B39 | 252ccc2 #54（原 N40） | 主机登记了执行者时，项目 Issue 没带 executor 也能接单 | `tests/route.prop.spec.ts`：随机执行者列表、Trigger 种类、是否指定执行者 | 是。反例 `[[dsh],{project,issue.assigned},"none"]` |
| B40 | 2b301bd、5dfa0e5、eca5e82（原 N36） | 改设置背后没有显式请求；重新排队的旧请求也能背书 | `tests/settings.prop.spec.ts`：本人或陌生人的请求，随机回答、重新排队、提议 | 是。去掉工具里的检查：陌生人能提议；去掉 eca5e82 整段检查：反例 `[true,[answer,requeue,propose]]`。第三轮加了一个 `it`（“refuses a request held again after a requeue or a hand-back”）：chat:b 排在 chat:a 的 Eval 后面时被重新排队；或 chat:b 从另一个会话挂到工单、再被 worker 交还。只去掉 requeued 那一行：反例 `["requeuedWhileWaiting"]`；只去掉 answered 那一行：反例 `["handedBack"]` |
| B41 | 9867175（原 N47 大部分） | 一致性套件 FakeHost：task.launch 不幂等、worker 事件不保留重放、超过 24.8 天的定时器立即触发、传输错误让进程崩溃 | `tests/conformance-kit.prop.spec.ts`：测试作为引擎经 RPC 驱动 FakeHost，随机重复 launch、断线重连、远近不同的日程、随时断开 | 是。四处分别改回都失败（重复 launch 得 4 个事件；断线后只收到 1 个；`2160000000ms` 立即触发；未处理的 EPIPE/ECONNRESET 让运行失败） |

### 第三轮补写（B42–B56，同一分支上的新提交）

| id | 来源 | 缺陷（修复前的错误行为） | 性质测试 | 回退验证 |
|---|---|---|---|---|
| B42 | 50dae80 #18（提醒卡片的回滚，与 2ace95d 同一写法） | 回答提醒卡片时状态没存好也确认 | `plugins/alcove/daily/internal/host/engine_prop_test.go` `TestProp_ReminderAnswersAckedOnlyOnceStored`：随机提醒、随机点击（完成/各种稍后）、随机磁盘失败 | 是。去掉回滚：`click on r0 acknowledged although not stored` |
| B43 | 4a7481b（原 N23） | 普通回合持久化失败后，不从游标重新消费 | `plugins/alcove/cloister/internal/core/turn_stream_prop_test.go` `TestProp_TurnsSurviveStateWriteFailures`：httptest 事件流，随机回合/策略事件，状态文件写不进去一段时间后恢复 | 是。改成忽略 `storeTurn` 的错误：反例 `[turn,turn,policy]`，`turn never delivered` |
| B44 | 0f56bb3 #48（原 N29） | `Core.Close` 不等后台工作 | `plugins/alcove/cloister/internal/core/close_prop_test.go` `TestProp_CloseWaitsForBackgroundWork`：随机延迟的后台任务、关闭中和关闭后再起的任务 | 是。`spawn` 改回 `go f()`：Close 返回后仍有任务在跑；去掉 closed 判断：关闭后起的任务照跑 |
| B45 | c31eaef（原 N08） | 连续两次整理后撤销，会复活中间的记忆 | `bundles/daily-tools/tests/daily-memory.prop.spec.ts`：记住、忘记、合并、丢弃、撤销的随机序列，对照参考模型 | 是。三次运行分别在第 164、146、40 个用例失败 |
| B46 | f1d2f8d（原 N48） | 一致性套件：引擎退出与断开之间的点击会丢 | `tests/conformance-kit.prop.spec.ts` “gets every reported click to an engine…”：点击在引擎退出前、后、退出中 | 是（手工改回 close 处理与旧的重放）：反例 `["clickWhileExiting",0]` |
| B47 | 9867175（原 N47 的 fake-engine 部分） | 假引擎在 hello 结果同一次读到的请求上回 not ready | 同文件 “fake engine answers requests that arrive with the hello result”：起 `conformance/fake-engine.mjs` 子进程，测试用 unix socket 扮演宿主，hello 结果后紧跟 1 到 4 个请求（同一次写或分两次） | 是。改回 `if (!ready) throw new RpcError(-32013, 'not ready')`：反例 `[1,true]`、`[1,false]` |
| B48 | 8c32f37（原 N10） | memory_read 不分页，整理时读不全 | `tests/daily-read.prop.spec.ts`：0 到 130 条记忆、部分已忘、可选 query、随机页大小，按 next_offset 读完 | 是。改回不带 offset：只读到第一页 |
| B49 | 699392a（原 N42 一部分） | memory_forget 只在最新 50 条里找 id | 同文件：1 到 120 条记忆，忘掉任意一条 | 是。反例 `[51,0]` |
| B50 | 37670bc（原 N43 一部分）、699392a（原 N42 一部分） | 日程 create/cancel/fired 不串行，取消失败时的触发会丢；schedule.fired 重放时不重发下一次 | 同文件：宿主慢、有时拒绝 create/cancel/下一次；宿主的计时器一次性，触发后丢掉并等下一次，没得到答复就重报。结束后宿主的计时器必须等于引擎的日程 | 是。去掉串行：反例为“失败的 cancel 与触发重叠”；去掉重放分支：反例为“下一次被拒后重报” |
| B51 | 02dae08 #37（原 N39） | 已有 Decision 的 Eval 不放掉，挡住新消息 | `tests/eval-release.prop.spec.ts`：线程被换回 Decision 之前的副本，随后 1 到 3 条新消息，在换回前或后到达 | 是。去掉 `due` 里的 Decision 判断：反例 `["ignore",1,false]` |
| B52 | d345935（原 N31） | 工单结束后没撤回还没发出的提问 | `tests/tickets.prop.spec.ts`（夹具 `tests/core-harness.ts`，是 `core-engine.spec.ts` 夹具的副本）：随机的提问/清除/进展汇报，再以停止、dropped 或 ready 结束 | 是。反例 `[["ask"],"stop"]` |
| B53 | c29014f（原 N15 的 reminders.go 一半） | 稍后提醒换了通道（从通知队列里找，通知已发出就找不到） | `plugins/alcove/daily/internal/host/reminders_prop_test.go` `TestProp_SnoozeKeepsReminderChat`：随机的飞书会话、通知是否已发出、是否镜像 | 是。改回从通知里取：`goes to "", want "oc_asked"` |
| B54 | cbcb7cd（原 N14 的 engine.go 一半） | 日程触发后提醒页不刷新 | 同文件 `TestProp_FiredScheduleLeavesPage`：随机顺序触发一组日程，看页面最后收到的 view | 是。去掉 `fireLocked` 里的 `changedLocked`：`page lists [s0 s1], want [s1]` |
| B55 | 28640fd（原 N17 一部分） | org.fired 存盘失败不回滚，重试被当成已处理 | `plugins/alcove/daily/internal/host/org_prop_test.go` `TestProp_OrgFiredAckedOnlyOnceStored`：随机上报（当前或别的发生次）、随机磁盘失败、失败后重试；每次确认后内存与盘上一致 | 是。去掉回滚：内存有 ledger，盘上没有 |
| B56 | db4165a（原 N16 一部分） | 飞书来的确认卡片在 Alcove 点按钮，答复没回原线程 | 同文件 `TestProp_CardAnswerKeepsItsThread`：随机的卡片来源与线程，随机点击 | 是。去掉 `answerRoute` 的飞书分支：答复落到 chat:main |

第三轮还写过一条“重复日程跨夏令时保持时刻”的性质，与 B25 重复，随后在提交 1195ee9 里删掉了，所以没有编号。

第二轮的 TS 测试用 `tests/prop-harness.ts`：它是 `tests/daily-host.spec.ts` 夹具的测试专用副本（那个文件没动），把 beforeEach/afterEach 改成 `setUp()`/`tearDown()`，每个生成的用例建一个新的 Runtime。`route.prop.spec.ts` 用的是已有的 `tests/fixtures/host.ts`。


## 二、在 main 上、本轮没写性质测试的修复

原因分三类：
- **R1**：需要 daily-tools 的完整 Runtime/引擎夹具。第二轮已把 `tests/daily-host.spec.ts` 的夹具复制成 `tests/prop-harness.ts`（另有现成的 `tests/fixtures/host.ts`），所以剩下的 R1 行都能写，只是本轮没写完。
- **R2**：第二轮重新核对过：N23–N28、N30 改的都是进程内代码（`plugins/alcove/cloister/internal/core`、`bundles/daily-tools/src`），已有的假对端够用：`core_test.go` 的 fakeCloister/fakeHost/fakeDaily、`turn_stream_integration_test.go` 的 httptest 事件流、dovetail sidecar 的 fakeAlcove、一致性套件的 FakeHost。所以这些行不再算“必须多进程”，改记为“能用现有假对端写、本轮没写”。真正需要多个真实进程或别的平台的，只有 `real_test.go`/`real_local_test.go` 那类对真实 Cloister 服务的端到端检查，以及第三节里只在 Windows/MSYS 出现的几条。
- **R3**：能写，但本轮没覆盖到，留给后续。

这些修复大多已有例子测试。这里只说明它们还没有性质测试，不代表它们没有被测试。

| id | 来源 | 缺陷 | 原因 |
|---|---|---|---|
| N01 | 3b81959 | registry 的临时空间没有上限 | R3 |
| N02 | 5868ceb | 安装前不核对下载包的 name/version 是否与索引条目一致 | R3（要走 Alcove 安装流程） |
| N03 | e00c143 | 引擎在接纳 owner 之前就收投递（host.hello 带 owner） | R1 |
| N04 | 43102a4 | 飞书通道关掉后，读到的事件仍会处理 | 第二轮已写 → B27 |
| N05 | 7d5da5e、8c32f37 | 飞书回复或提醒发给了不是当前绑定的会话 | 第二轮已写 → B28 |
| N06 | c31eaef、7eb5e62 | 飞书关闭后 larkPush/larkSend 仍发出 | 第二轮已写 → B29 |
| N07 | c31eaef | 导入技能后丢了脚本的可执行位 | 第二轮已写 → B33 |
| N08 | c31eaef | 连续两次整理后撤销，会复活中间的记忆 | 第三轮已写 → B45 |
| N09 | 7eb5e62 | 做完后停在 idle 的本地任务一直不清理；闲时整理会唤醒对话里的任务 | R1/R3 |
| N10 | 8c32f37 | memory_read 不分页，整理时读不全 | 第三轮已写 → B48 |
| N11 | d2352e1 | org.clear 不重发已清的组织条目，也不保留旧 id | 第二轮已写 → B32 |
| N12 | 2e695b4、201bab0、cbcb7cd、d99b531 | task.stop 取消失败后不能重试；停止后才启动的会话没有取消；追问与取消没有串行 | 第二轮已写 → B34 |
| N13 | 2e695b4 | task.input 不按 inputId 去重 | 第二轮已写 → B34 |
| N14 | cbcb7cd | PromptTask 失败时 task.input 不报错；触发后提醒页不刷新 | 第二轮已写 → B34；第三轮补了“提醒页刷新”那一半 → B54 |
| N15 | c29014f | 任务早完成会丢结果；稍后提醒换了通道；daily 设置页的旧快照会盖新的 | 第二轮已写 → B35、B36；第三轮补了 reminders.go 稍后提醒换通道那一半 → B53 |
| N16 | 5a0f882、689640b、db4165a | 重启后不取消仍在跑的任务；卡片、简报、整理、定时任务回不到原线程；提醒记录清理过早 | 部分。第三轮写了 db4165a（卡片答复回到飞书线程）→ B56；5a0f882、689640b（重启后取消仍在跑的任务、简报/整理/定时任务回原线程、提醒记录清理）没写，R3 |
| N17 | 77457c0、28640fd、3b97518、6294494、64beb22 | Outbox 回复不重试；org.fired 存盘失败不回滚；组织回合的回复还没发完就关回合；组织里设的提醒回不到组织；定时任务丢了提问通道 | 部分。第三轮写了 28640fd 的 org.fired 回滚 → B55；77457c0、3b97518、6294494、64beb22 和 28640fd 的“回复没发完就关回合”没写，R2/R3 |
| N18 | 33c9a4d | 提醒还没显示成功就被丢掉 | 第二轮已写 → B31、B30 |
| N19 | 8a0a246、2ace95d | 日程变更、卡片、点击还没存好就确认；待处理的发生次会丢 | 第二轮已写 → B30；另发现新缺陷 NB1 |
| N20 | 58f5f05 | SDK 的 tasks.upsert 发成 `{task:{}}`；plan.update 的形状没映射；个人票拆分、子票顺序、TreeTasks | R1/R3 |
| N21 | 91540f5 (#47 评审) | 子票沿用前置票的 worktree 时没取最近一次已开始的；cloister 的项目任务有竞态 | R1/R2 |
| N22 | 230eb02 (#47 评审) | 换执行者时旧 Worker 没读的输入丢了；拆分规则；anyOf | R1 |
| N23 | 4a7481b | 普通回合持久化失败后，不从游标重新消费 | 第三轮已写 → B43 |
| N24 | df5726b (#30)、721ea47、778a931 | 租约变化后运行时不是真只读；停不掉的运行时被当成已重启；重启完成后不复核租约 | R3（能用 core_test.go 的 fakeHost onAttach/failAttach 写，本轮没写） |
| N25 | 0643c68 (#38) | 回线后要等退避才重连事件流 | R3（进程内，能用 fakeCloister 写，本轮没写） |
| N26 | 67b6973 (#36) | 切走后本机仍执行已取消的回合；Trigger 还没全交出就关回合 | R1/R3（进程内，本轮没写） |
| N27 | 5719e0a (#40) | 云端和本机的线程名不一致；复制回放还没完就收消息 | R1/R3（进程内，本轮没写） |
| N28 | 0968302、6b9abf3、31ac0a6、fc353a4 (#39) | 派到云端时，结果不明、卡片关闭、认领缺失或保存不同步造成的问题 | R3（localtasks.go，能用 core_test.go 的假对端写，本轮没写） |
| N29 | 0f56bb3 (#48) | Core.Close 不等后台写完（spawn/WaitGroup） | 第三轮已写 → B44 |
| N30 | 28e439c 等（#13–#17 评审） | cloister 初版的一批评审修复：安全拉取、符号链接、删除前重新哈希、删除后 detach、网关授权缓存、答复丢失、批准后的加入消息、导出退避 | R3（进程内的一批评审修复，本轮没拆） |
| N31 | d345935 | 工单结束后没撤回还没发出的提问 | 第三轮已写 → B52 |
| N32 | ebc426c | GitHub 回复发到了另一个仓库 | R1 |
| N33 | aa17609 | inject 数组与工具过滤 | R1 |
| N34 | 945411a、c6e746e | trustedSources/observedSources 的准入 | R1 |
| N35 | 6bc755d、0cb5469、f65912d、9dd061d | acceptMode 上限与握手顺序：握手前该等而不是按最严的模式判，Decision 要等事务提交后再报 | R1 |
| N36 | 2b301bd、c27ca35、5dfa0e5、eca5e82 | 改设置和提示词时背后没有显式请求；重新排队的旧请求也能为改设置背书 | 第二轮已写 → B40 |
| N37 | 142aaf1、8f5f2e5、627992f | 确认卡没写全、过期后仍生效、保存与落账不在同一个事务里 | R1 |
| N38 | 443b89a | 同批评论到达时丢了项目派工与交付要求 | R1 |
| N39 | 02dae08 (#37) | 已有 Decision 的 Eval 不放掉，挡住新消息 | 第三轮已写 → B51（“重新评估排回队列”那一半没写） |
| N40 | 252ccc2 (#54) | 主机登记了执行者时，项目 Issue 没带 executor 也能接单 | 第二轮已写 → B39 |
| N41 | fa8c022 (#58) | relay 或线程仍待处理时 quiesce 仍然放行；宿主 transcript not found 时抛错 | 第二轮已写 → B37、B38；第三轮加强 B37，线程 pending 那一半的回退现在能测出 |
| N42 | 699392a | schedule.fired 重放时没有重发下一次；memory_forget 只在最新 50 条里查 id；宿主拒绝握手时引擎退出码不对；重启恢复会碰 host task；定时任务没按创建者准入 | 部分。第三轮写了 memory_forget → B49，schedule.fired 重放重发下一次 → B50；重复日程取时间已由 B25 覆盖；握手被拒的退出码、重启恢复碰 host task、定时任务按创建者准入没写，R1 |
| N43 | 37670bc | 日程 create/cancel/fired 不串行；host task 已取走的输入被当成未读 | 部分。第三轮写了日程 create/cancel/fired 串行 → B50；“host task 已取走的输入被当成未读”没写，R1 |
| N44 | 96fce2c、95ee93f | 路由首次启动位置、Assignment 结束后才接受的 launch、schedule_create 的 trigger_id；started 先于 launch 应答到达时丢了 host task | R1 |
| N45 | 01b2ed7 (#47) | 失败的子任务被当成取消；总 bot 工具在握手前就注册 | R1 |
| N46 | e0fbede (#32)、cf73d5c (#33)、6b5907e (#34)、3161678 (#35) | 复制各阶段 PR 里的评审修复（replica 的 JSON 子类型值、ReplicaPusher 卡在 pushing、会话日志等），没有逐条拆分 | R1/R3 |
| N47 | 9867175 | 一致性套件（测试工具）：握手竞态、传输错误、task 幂等与重放、长定时器分段 | 第二轮已写 → B41；第三轮补了 fake-engine 的握手竞态 → B47 |
| N48 | f1d2f8d | 一致性套件：引擎退出与断开之间的点击会丢 | 第三轮已写 → B46 |

## 三、不可写成性质测试

| id | 来源 | 内容 | 原因 |
|---|---|---|---|
| X01 | f12835d (#57) | orchestrator 处理提醒时直接用 schedule_create | 只改了提示词 |
| X02 | 907e5f7 (#55) | orchestrator 接明确请求，不论是不是代码改动 | 只改了提示词 |
| X03 | 5dee71f (#59) | admission 的仓库范围只写给主动发现的候选 | 只改了提示词（prompts/admission.md） |
| X04 | fa8c022 (#58) 的 prompts/dispatch.md 部分 | 用 purpose=result 宣布 worker 结果 | 只改了提示词 |
| X05 | 589e562 | 飞书事件用例依赖两个管道的到达顺序 | 测试自身不稳定 |
| X06 | c51c7dc (#49) 的 export_test 部分、627992f 的测试部分 | 测试代码里的数据竞争 | 只改了测试 |
| X07 | 81ec39f 的 registry pack 部分与 .gitattributes | Windows 上改名前要关闭句柄；脚本要按 LF 检出 | 只在 Windows 上出现 |
| X08 | 0f56bb3 (#48) 的 build.sh 部分 | MSYS 下的 cygpath 与 tar 参数 | 构建脚本 |
| X09 | 31f0031 (#53)，以及 13239e6、5d53fa5、d9b0c09、df77956 | E2E 报告不入库；CI 工作流；e2e 断言 | 文档、CI、e2e |
| X10 | 5868ceb 的 e2e/d1-cli.sh 部分、c51c7dc (#49) 的 d6-bothost 部分 | e2e 脚本 | e2e |

## 四、不在 main 上，跳过

这些只在 `origin/feat/standalone-p4` 分支上，代码没有进 main，所以没写测试。注意：本分支基于 5dee71f；第三轮结束时 origin/main 已前进到 40865b4（#56，daily 引擎离开 dsh），这一节的提交可能已经进了 main，本轮没有重新核对，也没有变基。

| 来源 | 内容 |
|---|---|
| 8656bc9 | daily 引擎改为独立 Node 程序（ADR 0009） |
| 2a9ee81 | 路由换代时重建 Index；重复的 prompt 按 running 保持忙碌；standalone 读 ~/.agents/skills |
| 0ebbd5e | 云端包的依赖用复制安装，避免 GNU tar 把同 inode 的文件归成硬链接 |
| c94fbc9 | 云端 dsh 包改用 tar 直接归档 |
| 02e421f | D1/D2 跟上不带 dsh 字段的 daily 包（main 上仍是旧规则） |
| f329a95、3f87df4 | build.sh 出错时的提示（chore） |

## 本轮发现的新缺陷

第一轮：没有。

第二轮：一条。第三轮：没有新的；NB1 确认也影响提醒卡片。

- **NB1**（B30 的模型找到的）：点击一张早于 keep（30 天）且还没回答的卡片时，如果状态文件写不进去，这张卡片会从内存里消失。原因是 `state.save` 在写盘之前就按“已回答且过期”把它从 `Cards` 里删了（`Host.Action` 先把 `Answered` 设好再存盘），而失败后的回滚只改回那张已经脱离 map 的卡片。结果：这个人再点一次得到 `no card "c"`，按钮在重启前都失效（盘上的卡片仍是未回答）。`answerReminderLocked` 的回滚是同一个写法，提醒卡片有同样的问题：第三轮写了 `TestProp_FailedReminderAnswerKeepsOldCard`（`engine_prop_test.go`，同样 `t.Skip("NEW BUG: …")`），去掉 Skip 在 main 上失败：`reminder r0 lost from memory`；B42 的主性质为此在“过期提醒的回答”上不放磁盘失败。测试 `TestProp_FailedClickKeepsOldCardAnswerable`（`engine_prop_test.go`）保留并 `t.Skip("NEW BUG: …")`；去掉 Skip 在 main 上失败：`cards map[] want map[x2:]`。主性质 `TestProp_EngineChangesAckedOnlyOnceStored` 为此在“过期卡片的点击”上不放磁盘失败。没有修，按约定只报告。

## 说明

- B16、B17、B20、B21、B22 依赖随机时序，所以既用 rapid 生成延迟和顺序，也用 `-race` 跑。在 main 上重复跑 3 到 6 次都通过。
- B21 和 B22 回退后能稳定失败，但 rapid 缩小反例时会提示 “flaky”，因为同一组输入不一定每次都复现同样的先后顺序。
- B13 到 B15 的“接近上限”场景直接预置一个将满的队列，以控制运行时间。生成数据的步骤不在持有锁时调用 `Draw`：rapid 缩小反例时，Draw 可能中途终止这一轮。
- 第二轮里依赖时序的：B34（并发的追问与停止）、B36（投递延迟）、B37、B41（断线重连）。都在 main 上用 `-race`（Go）或多次运行通过；B34 的两项回退在缩小反例时 rapid 提示 flaky。
- 第三轮依赖时序的：B44、B46、B47、B50、B54。B47 起真实的 fake-engine 子进程；在 main 上连跑 7 次都通过。
- 第三轮写的 Go 测试同样不在持有锁时调用 `Draw`（B56 起初违反了这一条，回退验证时缩小反例卡死在 `Close` 上，已改）。
- B41 的测试把一致性套件（`conformance/*.mjs`）当被测对象：测试自己扮演引擎，经 RPC 驱动 FakeHost，并把 `host.launch` 换成空函数，不起引擎进程。
