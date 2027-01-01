import { expect, type Page, test } from '@playwright/test'
import { ask, left, open, watch } from './engine'

// A file of a server that is open in a program, with the real engine. TestEditInBrowser in internal/acceptance runs this file, and is the program.

const line = (page: Page) => page.getByRole('group', { name: /^Open file / })
const status = (page: Page) => page.getByRole('contentinfo').getByRole('link', { name: / open$|at the server$/ })

test('a file is edited, somebody else changes it, and nothing is lost', async ({ page }) => {
  test.setTimeout(120_000)
  const problems = watch(page)
  await open(page)
  const row = left(page).getByRole('row', { name: /^notes\.txt/ })
  await row.click()
  await page.keyboard.press('F4')
  await expect(line(page)).toContainText('“notes.txt” from')
  await expect(line(page)).toContainText('is open. Each save goes to the server')
  expect(await ask<string>('opened')).toMatch(/\/Open files\/e_[^/]*\/notes\.txt$/)

  await ask('save')
  await expect(line(page)).toContainText(/The version of .* is at the server/, { timeout: 30_000 })
  await expect(status(page)).toHaveText('1 file is open')

  await ask('conflict')
  await expect(line(page)).toContainText('was changed at the server while you edited it', { timeout: 30_000 })
  await expect(line(page).getByRole('button', { name: 'Use mine' })).toBeVisible({ timeout: 30_000 })
  await expect(status(page)).toHaveText('1 save is not at the server')
  const folder = process.env['FILEBRIDGE_PICTURES']
  for (const [width, height, colorScheme] of [[1280, 800, 'light'], [1280, 800, 'dark'], [400, 760, 'light'], [400, 760, 'dark']] as const) {
    if (!folder) break
    await page.setViewportSize({ width, height })
    await page.emulateMedia({ colorScheme })
    await page.screenshot({ path: `${folder}/real-${width}-${colorScheme}.png` })
  }
  await page.setViewportSize({ width: 1280, height: 800 })

  // A page that is loaded again knows it too.
  await page.reload()
  await line(page).getByRole('button', { name: 'Use mine' }).click()
  await expect(line(page)).toContainText(/The version of .* is at the server/, { timeout: 30_000 })

  // A program is never opened, whatever it is called.
  await left(page).getByRole('row', { name: /^photo\.jpg/ }).click()
  await page.keyboard.press('F4')
  await expect(page.getByText(/“photo\.jpg” is a program/).first()).toBeVisible({ timeout: 30_000 })
  const backup = await ask<string>('backup')
  await line(page).filter({ hasText: 'notes.txt' }).getByRole('button', { name: /^Stop editing/ }).click()
  await expect(line(page).filter({ hasText: 'notes.txt' })).toHaveCount(0)

  // What the program has left beside the copy has its path, and the file manager shows where it is. Nothing here deletes it.
  const beside = page.getByRole('list', { name: /still on this computer from files that are not open any more/ })
  await expect(beside).toContainText(backup)
  if (folder) await page.screenshot({ path: `${folder}/left.png` })
  await beside.getByRole('button', { name: 'Show in folder' }).click()
  expect(`${await ask<string>('opened')}/notes.txt.bak`).toBe(backup)
  await ask('tidy')
  await page.evaluate(() => window.dispatchEvent(new Event('focus')))
  await expect(beside).toHaveCount(0)
  expect(problems).toEqual([])
})
