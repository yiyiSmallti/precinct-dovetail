# 宿主接口一致性套件

无第三方依赖，Node 22.19+ 直接跑。

| 文件 | 用途 |
| --- | --- |
| `rpc.mjs` | 行分隔 JSON-RPC 2.0 双向端点；每一帧按 `../protocol/host-interface.schema.json` 校验方向与字段 |
| `fake-host.mjs` | 宿主端参考实现（内存态）：积压重放、日程定时器与触发台账、模拟 worker、空闲退出 |
| `fake-engine.mjs` | 引擎端假实现（规则写死，无模型）：`remind <毫秒> <内容>` 建提醒，`task <内容>` 发起本机任务，其它回声 |
| `run.mjs` | 一致性场景，17 步（假引擎），见下 |

```
node conformance/run.mjs                              # 假宿主 + 假引擎
ENGINE_CMD="dsh --profile daily" node conformance/run.mjs   # 假宿主 + 真引擎（引擎实现后）
VERBOSE=1 node conformance/run.mjs                    # 打印每一帧
```

场景：首条 Trigger 拉起引擎并回复 → 设提醒 → 空闲退出 → 引擎不在时宿主到点提醒 → 投递失败后重启重发不重复 → 重放 Trigger 得 duplicate → card.create/card.check 往返 → T19 派活往返（`cardfor <for> <assignee> <title>` 带 for+blocks 建卡、原卡片等待、复用同卡、暂停的群被拒、结果以 h- 回到原卡片且 human:false、重发 duplicate）→ 本机任务往返 → 重启后日程全量对账且不重复提醒 → plan.update / executors.changed 往返 → T19 `rooms.changed` 全量替换所在的群。

宿主实现方（Alcove `daily` 边车、Cloister bot 宿主）用法：自己的宿主拉起 `node fake-engine.mjs`（cwd = 一个临时 bot 目录，带 `DAILY_TOOLS_HOST`、`DAILY_TOOLS_HOST_TOKEN`），对照 `fake-host.mjs` 的行为验收。

### 独立引擎

在 `bundles/daily-tools` 运行 `pnpm build`，再运行 `AGENTS=1 node conformance/run.mjs`。假宿主拉起打包后的 engine，脚本 agent 通过独立的 MCP stdio 子进程调用工具。此模式复用前八个宿主交付场景，再验证主会话和整理会话的并发与角色边界。崩溃恢复场景会等待工作区锁过期。默认模式继续覆盖假引擎的确认卡与计划编辑等协议示例。
