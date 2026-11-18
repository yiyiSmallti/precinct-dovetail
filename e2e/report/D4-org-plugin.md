# D4 组织：cloister 插件对真实 Cloister

结果：**通过** · 运行于 2026-11-18 03:14:54 UTC · dovetail 5719e0a · cloister 55bdccb

cloister 插件的核心（`plugins/alcove/cloister/internal/core`，假 Alcove 宿主与假 daily 边车）对真实的 access、sync、bothost 与假企微；编排器是替身，不跑真实沙盒。每个测试一份全新的云。

| 步骤 | 结果 | 细节 |
| --- | --- | --- |
| 加入、批准、策略、实例、本机回合、退出并取回导出 | ✅ | real Cloister: join, approve, policy, instance, device turns, leave, export fetched (2 triggers, 2 messages, workspace archive false) all passed --- PASS: TestRealCloister (1.32s)  |
| 组织工作区：同步与租约、网关令牌、只读设备、退出与撤销时删除 | ✅ | real Cloister org workspaces: mark, sync, gateway token, second device, cloud task skipped (no real sandboxes), revoke of one device, departure wiping every device all passed --- PASS: TestRealOrgWorkspace (1.08s)  |
| 云端 bot 的本机任务：卡片、接受、拒绝、停止、结果回传 | ✅ | --- PASS: TestRealLocalTask (5.58s)  |
| 邀请码加入：编的码被拒、手打的码能用、要批准、码不落盘 | ✅ | --- PASS: TestRealInvite (0.29s)  |
