import { expect, type Page, test } from '@playwright/test'
import { addKey } from './desktop'
import { ask, lastCopy, left, open, right, watch } from './engine'

// Copying with the real engine between this computer and an SSH server. TestCopyInBrowser in
// internal/acceptance runs this file, has the files and makes the server slow. In the end it
// compares every file on both sides.

const row = (pane: ReturnType<typeof left>, name: string) => pane.getByRole('row', { name: new RegExp(`^${name}`) })
/** For the rest of a large file, once the server is fast. A computer with other work needs its time for that. */
const whole = { timeout: 60_000 }
/** The state of the open transfer. The list of all transfers is still there, but hidden. */
const state = (page: Page) => page.getByLabel('State', { exact: true })
const file = (page: Page, name: string) =>
  page.getByRole('grid', { name: 'Files of this transfer' }).getByRole('row', { name: new RegExp(`^${name}`) })

/** How much of a file has arrived, in percent. */
const percentOf = async (page: Page, name: string) =>
  Number(/Copying (\d+)%/.exec((await file(page, name).textContent()) ?? '')?.[1] ?? -1)

/** Waits until more of a file has arrived than now. */
async function grows(page: Page, name: string): Promise<void> {
  const before = await percentOf(page, name)
  await expect.poll(() => percentOf(page, name)).toBeGreaterThan(Math.max(before, 0))
}

/** Copies what is selected in a pane, and opens the details of the new transfer. */
async function copy(page: Page, pane: ReturnType<typeof left>, how: 'mouse' | 'keyboard' = 'mouse'): Promise<void> {
  const details = lastCopy(page).getByRole('link', { name: 'Show details' })
  // The line belongs to the copy before until the engine has answered.
  const before = (await details.isVisible()) ? await details.getAttribute('href') : null
  await pane.getByRole('button', { name: /^Copy to/ }).click()
  if (before !== null) await expect(details).not.toHaveAttribute('href', before)
  await expect(details).toHaveAttribute('href', /^\/transfers\?id=[^&]+$/)
  await expect(details).toBeVisible()
  const address = await details.evaluate((link: HTMLAnchorElement) => link.href)
  if (how === 'keyboard') await details.press('Enter')
  else await details.click()
  await expect(page).toHaveURL(address)
  await expect(state(page)).toBeVisible()
}

const toFiles = (page: Page) => page.getByRole('link', { name: 'Files', exact: true }).click()

test('copy in both directions, whatever happens meanwhile', async ({ page }) => {
  test.setTimeout(240_000)
  const problems = watch(page)
  await open(page)

  // This computer begins in the home folder, and the other pane at the server.
  await expect(row(left(page), 'Photos')).toBeVisible()
  expect(new URL(page.url()).searchParams.get('left')).toBe(`local:${await ask<string>('home')}`)
  await row(right(page), 'backup').dblclick()
  await expect(row(right(page), 'Reports')).toBeVisible()

  await test.step('two files and a folder go to the server, while the page is loaded again', async () => {
    await ask('slow')
    await row(left(page), 'notes\\.txt').click()
    await row(left(page), 'todo\\.txt').click({ modifiers: [addKey(page)] })
    await row(left(page), 'Photos').click({ modifiers: [addKey(page)] })
    await copy(page, left(page), 'keyboard')
    await expect(page.getByRole('heading', { level: 1, name: 'Photos and 2 others' })).toBeVisible()
    await grows(page, 'beach\\.jpg')
    await page.reload()
    await grows(page, 'beach\\.jpg')
    await expect(state(page)).toContainText('Copying')

    await page.getByRole('button', { name: 'Pause', exact: true }).click()
    await expect(state(page)).toContainText('Paused')
    await expect(file(page, 'beach\\.jpg')).toContainText('Queued')
    await page.getByRole('button', { name: 'Resume', exact: true }).click()
    await grows(page, 'beach\\.jpg')
    await ask('fast')
    await expect(state(page)).toContainText('Copied, some skipped', whole)
    await page.getByRole('tab', { name: 'Skipped 1' }).click()
    await expect(file(page, 'latest\\.jpg')).toContainText('"latest.jpg" is a symbolic link')
    await toFiles(page)
    await expect(row(right(page), 'Photos')).toBeVisible()
  })

  await test.step('folders come back, although the key of the server changes and a file is gone', async () => {
    await row(left(page), 'Incoming').dblclick()
    await expect(left(page).getByText('This folder is empty')).toBeVisible()
    await ask('slow')
    await row(right(page), 'Photos').click()
    await row(right(page), 'Reports').click({ modifiers: [addKey(page)] })
    await copy(page, right(page))
    await grows(page, 'beach\\.jpg')
    await ask('new-key')
    await expect(state(page)).toContainText('Needs you')
    await expect(state(page)).toContainText('The key of this server has changed')
    await page.getByRole('button', { name: 'Review the server key' }).click()
    const alarm = page.getByRole('dialog', { name: /^Do not connect/ })
    await alarm.getByRole('textbox').fill('replace')
    await alarm.getByRole('button', { name: 'Replace the key' }).click()
    await grows(page, 'beach\\.jpg')
    await ask('fast')
    await expect(state(page)).toContainText('Not complete', whole)
    await page.getByRole('tab', { name: 'Failed 1' }).click()
    await expect(file(page, 'draft\\.txt')).toContainText('does not exist')
    await ask('restore')
    await page.getByRole('button', { name: 'Retry the one that failed' }).click()
    await expect(state(page)).toContainText('Copied')
    await toFiles(page)
    await expect(row(left(page), 'Reports')).toBeVisible()
  })

  await test.step('a cancelled copy leaves nothing', async () => {
    await left(page).getByRole('button', { name: 'Back', exact: true }).click()
    await ask('slow')
    await row(left(page), 'film\\.mov').click()
    await copy(page, left(page))
    await grows(page, 'film\\.mov')
    expect(await ask<boolean>('partial')).toBe(true)
    await page.getByRole('button', { name: 'Cancel' }).click()
    await page.getByRole('dialog').getByRole('button', { name: 'Cancel the transfer' }).press('Enter')
    await expect(state(page)).toContainText('Cancelled')
    await expect(file(page, 'film\\.mov')).toContainText('Not copied')
    await expect.poll(() => ask<boolean>('partial')).toBe(false)
    await toFiles(page)
    await expect(row(right(page), 'film\\.mov')).toHaveCount(0)
  })

  await test.step('a transfer goes on when the engine has started again', async () => {
    await row(left(page), 'film\\.mov').click()
    await copy(page, left(page))
    await grows(page, 'film\\.mov')
    await ask('restart')
    await expect(page.getByRole('dialog', { name: 'The engine cannot be reached' })).toContainText('filebridge ui')
    await open(page)
    await page.getByRole('link', { name: 'Transfers', exact: true }).click()
    await page.getByRole('link', { name: 'film.mov' }).first().click()
    await grows(page, 'film\\.mov')
    await ask('fast')
    await expect(state(page)).toContainText('Copied', whole)
    await expect(file(page, 'film\\.mov')).toContainText(/Copied.*Read back and compared/)
  })

  expect(problems).toEqual([])
})
