# @precinct/daily-tools

daily 插件的引擎组合包（Dovetail PRD D3）。引擎代码引入自
[deepseek-ai/dsh-superagent-prototype](https://github.com/deepseek-ai/dsh-superagent-prototype) `6337fc8`（MIT，见
`LICENSE.dsh-superagent-prototype`），已升级到 dsh `0.2.1-rc.5`。

改造按增量进行：

1. 引入原型并在 rc.5 上跑绿（当前）。`scripts/`、上游 README/SETUP 未引入，相应测试已删。`docs/` 是上游设计文档，仅作参考，
   与本仓库实现不一致之处以 [HOST-INTERFACE.md](HOST-INTERFACE.md) 与 `../../docs/SPEC.md` 为准。
2. 删除 GitHub、飞书 Source、面板与 Setup，改为 `host` Source（`source.deliver` / `channel.send`）。
3. `HostExecutor`：本机任务走 `task.launch` / `task.input` / `task.stop`。
4. memory、schedule 工具与表，`engine.idle`；用假宿主跑 D3 e2e。

```sh
pnpm install
pnpm typecheck   # 已知 4 处面板/http 类型错误，增量 2 随面板删除
pnpm test        # 已知 1 个飞书用例在上游同样失败，增量 2 随飞书删除
pnpm conformance # 宿主接口一致性套件
```
