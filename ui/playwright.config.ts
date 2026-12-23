import { defineConfig } from '@playwright/test'

// The address that internal/acceptance gives to a test with the real engine, together with the
// name of its file. Without it, the tests with the fake engine run.
const real = process.env['FILEBRIDGE_E2E'] !== undefined
const address = 'http://127.0.0.1:5199'

export default defineConfig({
  testDir: 'e2e',
  testMatch: real ? ['engine.spec.ts', 'copy.spec.ts', 'moves.spec.ts', 'tabs.spec.ts'] : 'fake.spec.ts',
  // Pictures of what has failed.
  outputDir: 'node_modules/e2e-results',
  forbidOnly: true,
  fullyParallel: true,
  // No second try: a test that only passes sometimes shows a problem, here or in the screens.
  retries: 0,
  expect: { timeout: 10_000 }, // for slow computers
  use: {
    baseURL: address,
    viewport: { width: 1280, height: 800 },
    screenshot: 'only-on-failure',
  },
  ...(!real && {
    webServer: { command: 'npm run dev -- --mode fake --port 5199 --strictPort', url: address },
  }),
})
