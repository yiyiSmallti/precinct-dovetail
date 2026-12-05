// 不变量审查（invariants/dovetail-daily-tools.md）的属性测试，不进 `pnpm test`（vitest.config.ts 只收 tests/**/*.spec.ts）。
// 运行：npx vitest run --config vitest.invariants.config.ts
// 反例（预期失败）：INVARIANTS_CEX=1 npx vitest run --config vitest.invariants.config.ts
// 修好的反例转正到 tests/invariants/*.invariant-fixed.spec.ts，由 `pnpm test` 运行；cex 文件可能一个不剩，所以 cex 模式允许没有测试文件。
import { defineConfig } from 'vitest/config'
const cex = !!process.env.INVARIANTS_CEX
export default defineConfig({ test: {
  include: [cex ? 'tests/invariants/**/*.invariant-cex.test.ts' : 'tests/invariants/**/*.invariant.test.ts'],
  testTimeout: 120_000,
  passWithNoTests: cex,
} })
