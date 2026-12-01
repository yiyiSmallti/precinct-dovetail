import { defineConfig } from 'vitest/config'

export default defineConfig({ test: { include: ['e2e/d6*.spec.ts'], testTimeout: 15_000 } })
