import { appendFileSync } from 'node:fs'
import { join } from 'node:path'
import { expect, type Page, test } from '@playwright/test'
import { put, takeFiles } from './desktop'

// Files from the disk of this computer that are dropped into a pane, or chosen with "Upload…", with the fake engine. Only a real browser
// reads folders and refuses a file that has changed. The rules for names, breaks and answers are in handover.test.ts and upload.test.tsx.

type Fake = { delay: number; offline: boolean; drops: { room: number; kept: string[] }; transfers: { list: () => { sources: { path: string }[] }[] } }
declare const fake: Fake

const documents = 'local:home/user/Documents'
const photos = 'c_k3v7m2q9ab4x:photos' // "Backup server"

const pane = (page: Page, side: 'Left' | 'Right') => page.getByRole('region', { name: `${side} pane` })
const grid = (page: Page, side: 'Left' | 'Right') => pane(page, side).getByRole('grid')
const row = (page: Page, side: 'Left' | 'Right', name: string) =>
  pane(page, side).getByRole('row', { name: new RegExp(`^${name.replaceAll(/[.()]/g, String.raw`\$&`)}`) })
const handing = (page: Page) => page.getByRole('group', { name: 'Handing over' })
const lastCopy = (page: Page) => page.getByRole('group', { name: 'Last copy' })

/** Fills the disk of the engine when it has begun with a drop, so that everything stays as it is until there is room again. */
const hold = (page: Page) => page.waitForFunction(() => fake.drops.kept.length > 0 && ((fake.drops.room = 0), true))
const goOn = (page: Page) => page.evaluate(() => (fake.drops.room = 1e12))

async function open(page: Page, left: string, right: string): Promise<void> {
  await page.goto(`/files?${new URLSearchParams({ left, right })}`)
  await expect(grid(page, 'Left').getByRole('row').nth(1)).toBeVisible()
  await expect(grid(page, 'Right').getByRole('row').nth(1)).toBeVisible()
}

test('a folder from the disk goes into the folder below the pointer, with everything in it', async ({ page, browserName }, info) => {
  // Only Chromium can be given a folder in a test. Whoever drops one in Safari should see the same, which nobody has tried.
  test.skip(browserName !== 'chromium', 'no test can drop a folder there')
  const disk = (name = '') => join(info.outputDir, 'disk', name)
  const files = Object.fromEntries(Array.from({ length: 250 }, (_, n) => [`Çalışma/notes/note ${n}.txt`, `note ${n}`]))
  put(disk(), { ...files, 'Çalışma/empty/': '', 'Çalışma/film.mov': Buffer.alloc(9_000_000), 'Çalışma/link': '-> film.mov', 'report.pdf': 'a report' })
  await open(page, documents, photos)
  const held = await takeFiles(page, [disk('Çalışma'), disk('report.pdf')])
  await held.over(pane(page, 'Right').getByText(/\d+ entries/))
  await expect(pane(page, 'Right').getByText('Copy here')).toBeVisible()
  await page.evaluate(() => (fake.delay = 20))
  // Nothing in between: after 800 ms over it, the folder opens. What the pointer says there is in upload.test.tsx.
  await held.over(row(page, 'Right', '2023 Garden'))
  await held.drop()
  await expect(pane(page, 'Right').getByText('Copy to "2023 Garden"')).toHaveCount(0)
  await hold(page)
  await expect(handing(page)).toContainText(/^Handing over 252 files, [\d.]+ \w?B of 9\.00 MB\. Do not close this page yet\./)

  // It goes on behind another screen, and the browser asks before the page goes.
  await page.getByRole('link', { name: 'Trash', exact: true }).click()
  const asked = page.waitForEvent('dialog')
  const reload = page.evaluate(() => window.location.reload())
  await (await asked).dismiss()
  await reload
  await goOn(page)
  await page.getByRole('link', { name: 'Transfers', exact: true }).click()
  await page.getByRole('link', { name: '252 files' }).click({ timeout: 30_000 })
  await expect(page.getByLabel('State', { exact: true }).getByText('a browser')).toBeVisible()
  await page.getByRole('link', { name: 'Files', exact: true }).click()
  await expect(page.getByText(/^A browser leaves out links/).first()).toBeVisible()
  await expect(lastCopy(page)).toContainText(/^252 files copied/, { timeout: 30_000 })
  expect(await page.evaluate(() => fake.drops.kept)).toEqual([])
  await row(page, 'Right', '2023 Garden').dblclick()
  await row(page, 'Right', 'Çalışma').dblclick()
  await expect(row(page, 'Right', 'film.mov')).toContainText('2024-05-01')
  await row(page, 'Right', 'notes').dblclick()
  await expect(pane(page, 'Right').getByText('250 entries')).toBeVisible()
})

test('a folder opens below files that are held over it, and closes again if they leave the window', async ({ page }, info) => {
  const disk = (name = '') => join(info.outputDir, 'disk', name)
  put(disk(), { 'a.txt': 'a' })
  await open(page, documents, photos)
  const held = await takeFiles(page, [disk('a.txt')])
  await held.over(row(page, 'Right', '2023 Garden'))
  await expect(row(page, 'Right', 'IMG_00001.jpg')).toBeVisible()
  await held.over(row(page, 'Left', 'Projects'))
  await expect(row(page, 'Left', 'website')).toBeVisible()
  await held.leave()
  await expect(row(page, 'Right', '2023 Garden')).toBeVisible()
  await expect(row(page, 'Left', 'Projects')).toBeVisible()
  await expect(page.getByText('Copy here')).toHaveCount(0)

  // Outside of the panes, a drop does nothing, and nobody leaves the page.
  const again = await takeFiles(page, [disk('a.txt')])
  await again.over(page.getByRole('navigation', { name: 'Screens' }))
  await again.drop()
  await expect(handing(page)).toHaveCount(0)
  expect(new URL(page.url()).pathname).toBe('/files')
})

test('a file that has changed after the drop is left out, and the others arrive', async ({ page }, info) => {
  const disk = (name = '') => join(info.outputDir, 'disk', name)
  put(disk(), { 'a.txt': 'a', 'b.txt': 'b', 'c.txt': 'c' })
  await open(page, documents, photos)
  await page.evaluate(() => (fake.delay = 300))
  const held = await takeFiles(page, ['a.txt', 'b.txt', 'c.txt'].map((name) => disk(name)))
  await held.over(pane(page, 'Right').getByText(/\d+ entries/))
  await held.drop()
  await hold(page)
  appendFileSync(disk('c.txt'), 'and more')
  // The other screens say it too, because somebody can close the page there.
  await page.getByRole('link', { name: 'Transfers', exact: true }).click()
  await goOn(page)
  await expect(page.getByText('"c.txt" was not copied: it was changed or cannot be read.')).toBeVisible({ timeout: 15_000 })
  await page.getByRole('link', { name: 'Files', exact: true }).click()
  await expect(page.getByText('"c.txt" was not copied: it was changed or cannot be read.').first()).toBeVisible({ timeout: 15_000 })
  await expect(lastCopy(page)).toContainText(/^2 files copied/, { timeout: 15_000 })
})

test('with the keys alone: files, one of them with a name in use, and then a folder', async ({ page }, info) => {
  const disk = (name = '') => join(info.outputDir, 'disk', name)
  put(disk(), { 'one/empty.txt': '1', 'one/report.pdf': 'one', 'two/report.pdf': 'two', 'site/img/logo.svg': '<svg/>' })
  await open(page, documents, photos)
  const button = pane(page, 'Left').getByRole('button', { name: 'Upload…' })
  await button.press('Enter')
  let chooser = page.waitForEvent('filechooser')
  await page.getByRole('menuitem', { name: 'Files…' }).press('Enter')
  await (await chooser).setFiles(['one/empty.txt', 'one/report.pdf', 'two/report.pdf'].map((name) => disk(name)))
  const question = page.getByRole('dialog', { name: '1 of 2 names is there already' })
  await expect(question).toContainText('"empty.txt" is in "This computer: home/user/Documents" already.')
  await expect(question.getByRole('button', { name: 'Keep both' })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(page.getByText('There were two files called "report.pdf", so one is called "report (2).pdf".').first()).toBeVisible({ timeout: 15_000 })
  for (const name of ['empty (2).txt', 'report.pdf', 'report (2).pdf']) await expect(row(page, 'Left', name)).toBeVisible({ timeout: 15_000 })

  await button.press('Enter')
  chooser = page.waitForEvent('filechooser')
  await page.getByRole('menuitem', { name: 'A folder…' }).press('Enter')
  // Nobody waits for the end of this: in WebKit, a test sometimes hears nothing of it, although the page has got the folder.
  void (await chooser).setFiles(disk('site')).catch(() => {})
  await row(page, 'Left', 'site').dblclick({ timeout: 15_000 })
  await expect(row(page, 'Left', 'img')).toBeVisible()
})

test('a full disk stops it for a while, and everything has room in a narrow window', async ({ page }, info) => {
  const disk = (name = '') => join(info.outputDir, 'disk', name)
  put(disk(), { 'film.mov': Buffer.alloc(9_000_000) })
  await open(page, documents, photos)
  const held = await takeFiles(page, [disk('film.mov')])
  await page.evaluate(() => (fake.delay = 300))
  await held.over(pane(page, 'Right').getByText(/\d+ entries/))
  await held.drop()
  await hold(page)
  await expect(page.getByText(/^There is not enough room on this computer\. .* It goes on by itself when that is over\.$/)).toBeVisible()
  for (const width of [900, 640, 400]) {
    await page.setViewportSize({ width, height: 800 })
    await expect(handing(page).getByRole('button', { name: 'Cancel' })).toBeInViewport()
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width)
  }
  await goOn(page)
  await expect(handing(page)).toHaveCount(0, { timeout: 15_000 })
})
