import { expect, type Page, test } from '@playwright/test'
import { lastCopy, left, open, watch, ask } from './engine'

// A browser opens at most six connections to one address, for all of its tabs together, and the
// screens keep one open to hear about transfers. Only the real engine can show that the tabs do
// not lock each other out. TestManyTabsInBrowser in internal/acceptance runs this file.

const state = (page: Page) => page.getByLabel('State', { exact: true })

test('seven tabs work side by side during a copy', async ({ context }) => {
  test.setTimeout(160_000)
  const pages: Page[] = []
  const problems: string[][] = []
  for (let n = 0; n < 7; n++) {
    const page = await context.newPage()
    problems.push(watch(page))
    pages.push(page)
    await open(page)
    await expect(left(page).getByRole('row', { name: /^film\.mov/ })).toBeVisible()
  }
  const [first, last] = [pages[0], pages.at(-1)]
  if (!first || !last) throw new Error('there are no tabs')

  await left(first).getByRole('row', { name: /^film\.mov/ }).click()
  await left(first).getByRole('button', { name: /^Copy to/ }).click()
  await lastCopy(first).getByRole('link', { name: 'Show details' }).click()
  const { pathname, search } = new URL(first.url())
  for (const page of pages) {
    await page.getByRole('link', { name: 'Transfers', exact: true }).click()
    if (page !== first) await page.getByRole('link', { name: 'film.mov' }).click()
    await expect(state(page)).toContainText('Copying')
    expect(page.url()).toContain(pathname + search)
  }

  // A click in one of them takes effect at once, and all others see it.
  await first.getByRole('button', { name: 'Pause', exact: true }).click()
  for (const page of pages) await expect(state(page)).toContainText('Paused')
  await last.getByRole('button', { name: 'Resume', exact: true }).click()
  for (const page of pages) await expect(state(page)).toContainText('Copying')

  // Loading a page again needs several connections at once.
  await last.reload()
  await expect(state(last)).toContainText('Copying')
  await ask('fast')
  // The rest of the file takes its time on a computer with other work.
  for (const page of pages) await expect(state(page)).toContainText('Copied', { timeout: 60_000 })
  expect(problems.flat()).toEqual([])
})
