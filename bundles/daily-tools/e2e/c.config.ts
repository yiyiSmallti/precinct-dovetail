import { defineConfig } from 'vitest/config'

export default defineConfig({ test: { include: ['e2e/c-*.spec.ts'], testTimeout: 30_000, fileParallelism: false } })
