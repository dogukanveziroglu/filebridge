import { defineConfig } from '@playwright/test'

// The address that internal/acceptance gives to a test with the real engine, together with the
// name of its file. Without it, the tests with the fake engine run.
const real = process.env['FILEBRIDGE_E2E'] !== undefined
const address = 'http://127.0.0.1:5199'
// The engine of Safari, see README.md. It gets the screens as they are built, because the build writes the style sheets so that Safari
// understands all of them.
const isWebkit = process.env['FILEBRIDGE_BROWSER'] === 'webkit'
const built = 'node_modules/fake-screens'
const command = isWebkit
  ? `npx vite build --mode fake --outDir ${built} && npx vite preview --mode fake --outDir ${built} --port 5199 --strictPort`
  : 'npm run dev -- --mode fake --port 5199 --strictPort'

export default defineConfig({
  testDir: 'e2e',
  testIgnore: real ? 'fake*.spec.ts' : undefined,
  testMatch: real ? '*.spec.ts' : 'fake*.spec.ts',
  // Pictures of what has failed.
  outputDir: 'node_modules/e2e-results',
  forbidOnly: true,
  fullyParallel: true,
  // No second try: a test that only passes sometimes shows a problem, here or in the screens.
  retries: 0,
  timeout: isWebkit ? 60_000 : 30_000, // on Linux, WebKit draws without the help of a graphics card, and needs twice the time of Chromium
  expect: { timeout: 10_000 }, // for slow computers
  use: {
    baseURL: address,
    viewport: { width: 1280, height: 800 },
    screenshot: 'only-on-failure',
  },
  // Without a window, WebKit does not know the keys of the clipboard on Linux. And all windows have one clipboard, so these tests come one after the other.
  projects: isWebkit
    ? [
        { name: 'webkit', grepInvert: /@clipboard/, use: { browserName: 'webkit' } },
        { name: 'webkit-window', grep: /@clipboard/, workers: 1, use: { browserName: 'webkit', headless: false } },
      ]
    : [{ name: 'chromium', use: { browserName: 'chromium' } }],
  ...(!real && {
    webServer: { command, url: address },
  }),
})
