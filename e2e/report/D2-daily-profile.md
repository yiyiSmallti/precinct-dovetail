# D2 daily profile

结果：**通过** · 运行于 2026-11-14 06:07:44 UTC · dovetail 13239e6 · dsh 0.2.1-rc.5

daily 包（边车 + 随包引擎 + profile patch）装进 Alcove 同款的 daily profile（dsh `sdk` 模板）后能真正启动。dsh 用钉住的版本：daily 的 `engines.dsh` 不收别的预发布版本（见脚本注释）。

| 步骤 | 结果 | 细节 |
| --- | --- | --- |
| 打包 daily（边车 + 随包引擎 + profile patch） | ✅ | precinct-daily-0.1.0-alpha.23.tgz，引擎随包（node_modules/@precinct/daily-tools） |
| 按 Alcove 的做法建 daily profile（sdk 模板）并安装 | ✅ | sdk 模板 + `dsh plugin add`，patch 干净套上（没有 entry not found） |
| 工具范围：没有文件、shell、MCP、子代理；主 Session 能联网与用技能，执行器不能 | ✅ | 文件、shell、MCP、子代理在 profile 层全部 disabled；主 Session 有 tool-web、tool-skill、skill-filesystem，执行器一个都没有 |
| 启动 daily 回合进程：所有条目激活 | ✅ | dsh --profile daily 起了一轮：没有 did not activate，stderr 里没有 error |
