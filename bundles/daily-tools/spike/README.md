# 验证周第 6 项的 spike

不是产品代码，D3 引擎改造时作为起点。放进原型仓库（dsh-superagent-prototype `6337fc8`，依赖升到 dsh 0.2.1-rc.5）即可运行：

- `daily-host.ts` → 原型的 `src/sources/daily-host.ts`
- `daily-host.spec.ts` 是测试的后半段；前半段照抄原型 `tests/runtime.spec.ts` 从开头到 `afterEach` 的测试脚手架，然后 `pnpm vitest run tests/daily-host.spec.ts`

结论见 [`docs/engine-extraction-assessment.md`](../../../docs/engine-extraction-assessment.md)。
