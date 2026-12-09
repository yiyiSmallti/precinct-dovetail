# D4 组织：cloister 插件对真实 Cloister

结果：**通过** · 运行于 2026-12-09 02:15:32 UTC · dovetail 7cc83b3 · cloister 7b9e4f5

cloister 插件的核心（`plugins/alcove/cloister/internal/core`，假 Alcove 宿主与假 daily 边车）对真实的 access、sync、bothost 与假企微；编排器是替身，不跑真实沙盒。每个测试一份全新的云。

| 步骤 | 结果 | 细节 |
| --- | --- | --- |
| 加入、批准、策略、实例、本机回合、退出并取回导出 | ✅ | real Cloister: join, approve, policy, instance, device turns, leave, export fetched (2 triggers, 2 messages, workspace archive false) all passed --- PASS: TestRealCloister (1.31s)  |
| 组织工作区：同步与租约、网关令牌、只读设备、会话层合并失败时不同步不派发、退出与撤销时删除 | ✅ | real Cloister org workspaces: mark, sync, gateway token, second device, failed layers.flush stopping sync and dispatch, cloud task skipped (no real sandboxes), revoke of one device, departure wiping every device all passed --- PASS: TestRealOrgWorkspace (1.14s)  |
| 云端 bot 的本机任务：卡片、接受、拒绝、停止、结果回传 | ✅ | --- PASS: TestRealLocalTask (5.70s)  |
| 邀请码加入：编的码被拒、手打的码能用、要批准、码不落盘 | ✅ | --- PASS: TestRealInvite (0.28s)  |
| 会话仓库：旧连廊暂存后补传、三轮三段、离线补传、回包丢失、重启重发、待确认段丢失按 seq 认下、结束、个人不传、删除时清掉中断写入的临时段 | ✅ | --- PASS: TestRealSessions (3.26s)  |
