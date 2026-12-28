import { test } from '@playwright/test'
import { ask } from './engine'

// Only for TestKilledInBrowser in internal/acceptance: the tests are gone while a page is open.

test('a browser whose tests are gone', async ({ page }) => {
  test.setTimeout(60_000) // longer than the other side waits for its end
  await page.goto('about:blank')
  await ask('kill').catch(() => {}) // nobody answers any more
  await new Promise(() => {})
})
