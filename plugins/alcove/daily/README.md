# alcove/daily

个人日常 bot 的 Alcove 侧（Dovetail SPEC 第 5 节，里程碑 M3，验收 D2）。包里有两样东西：

- Go 边车 `bin/daily-sidecar*`（源码 `sidecar/`、`internal/`）：Alcove 宿主扩展协议 v1 的插件端，同时是 [`daily-tools` 宿主接口 v1](../../../bundles/daily-tools/HOST-INTERFACE.md) 的宿主端。
- 组合包 patch `cordis.patch.yml`：daily profile 的工具范围（后续 PR 补上关文件、shell、MCP、子代理）。依赖 `@precinct/daily-tools`（引擎本体）。`alcove.profiles: ["daily"]` 让 Alcove 先建好 daily profile 再装本包。

## 边车做什么

| 事件 | 处理 |
| --- | --- |
| 用户在通用对话视图里输入（`onInboxInput{id,text,ts}`） | 落盘成 `source: chat` 的 Trigger（id `chat-<输入 id>`，同一输入 id 只收一次），再应答 Alcove |
| 积压里有 Trigger | 引擎没在跑就 `runtime.ensure("daily", <bot 工作区>, {DAILY_TOOLS_HOST, DAILY_TOOLS_HOST_TOKEN})` 拉起回合进程；握手后按顺序 `source.deliver`，引擎应答后才从积压删除 |
| 引擎 `channel.send` | `inbox.post` 到对话视图（同 id 再投即更新）；带按钮的消息投成卡片，按钮点击（`onUiAction`）由边车落账，消息属于某个 Ticket 时补一条 Trigger 告诉引擎结果 |
| 引擎 `schedule.sync/set/cancel` | 边车保存日程副本并自己计时 |
| 日程到点 | `notify` 直接投到对话视图，不拉起引擎；`trigger` 生成 `source: schedule` 的 Trigger 走正常唤醒。都会给引擎补 `schedule.fired`：一次性日程等下次握手再送，重复日程马上拉起引擎让它算下一次 |
| 引擎空闲超过 3 分钟（`PRECINCT_DAILY_IDLE_AFTER` 可改） | `engine.idle`，引擎落库后退出；回合进行中则按 `retryAfterMs` 再问 |
| 引擎意外断开、拉起后 90 秒未握手 | 退避（2 秒起，翻倍，上限 5 分钟）后再拉起 |

不声明 `task.local`：Alcove 宿主扩展协议没有让插件在工作区里起 worker 的方法，引擎的 worker 留在回合进程里跑。

## 目录与状态

- bot 工作区：`<Alcove 数据目录>/bot`，即 Windows `%LOCALAPPDATA%\Alcove\bot`、macOS `~/Library/Application Support/Alcove/bot`；`ALCOVE_DATA_DIR` 与 Alcove 一样可以改。引擎的 SQLite 在这里，边车自己的状态是同目录的 `alcove-daily-host.json`（积压、未确认的 `schedule.fired`、日程副本、已触发台账、输入去重、卡片），整文件原子替换。边车不读引擎的 SQLite。
- 本机端点：Windows 是只给当前用户的命名管道 `\\.\pipe\precinct-daily-<随机>`；macOS/Linux 是临时目录下 0700 子目录里的 0600 套接字，路径短，避开 macOS 104 字节上限。

## 构建与测试

```
plugins/alcove/daily/build.sh        # bin/：Windows exe、macOS 通用二进制（arm64+amd64）、Linux（只给 e2e）
go test ./plugins/alcove/daily/...   # 边车对假 Alcove + 一致性套件的假引擎（需要 node）
```

macOS 通用二进制由 `tools/machofat` 在任意平台合成，各切片保留 Go 链接器的 ad-hoc 签名；发布前在 Mac 上用 Developer ID 重签并公证。
