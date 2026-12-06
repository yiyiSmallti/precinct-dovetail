import { defineConfig } from 'vitest/config'
// The engine benchmarks: `pnpm bench`. Each prints its timings; none asserts a number, so a slow machine does not fail.
export default defineConfig({ test: { include: ['bench/**/*.bench.ts'], testTimeout: 600_000, hookTimeout: 120_000, fileParallelism: false, disableConsoleIntercept: true } })
