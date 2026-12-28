import { expect, type Page, test } from '@playwright/test'

// What a search has found, in the clipboard and in a drag, with the fake engine. Only a real browser sends the events for these.
// Every other case is in hits.test.tsx.

type Fake = { walks: { pace: number } }
declare const fake: Fake

const photos = 'c_k3v7m2q9ab4x:photos' // "Backup server"

const pane = (page: Page, side: 'Left' | 'Right') => page.getByRole('region', { name: `${side} pane` })
const grid = (page: Page, side: 'Left' | 'Right') => pane(page, side).getByRole('grid')
const row = (page: Page, side: 'Left' | 'Right', name: string) => pane(page, side).getByRole('row', { name: new RegExp(`^${name.replaceAll(/[.()]/g, String.raw`\$&`)}`) })
const last = (page: Page, what: string) => page.getByRole('group', { name: `Last ${what}` })

test.beforeEach(async ({ context }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write'])
})

async function open(page: Page, text: string, pace?: number): Promise<void> {
  await page.goto(`/files?${new URLSearchParams({ left: 'local:home/user', right: photos })}`)
  await expect(row(page, 'Right', '2023 Garden')).toBeVisible()
  await expect(row(page, 'Left', 'Documents')).toBeVisible()
  if (pace !== undefined) await page.evaluate((so) => (fake.walks.pace = so), pace)
  await pane(page, 'Left').getByRole('searchbox').fill(text)
  await pane(page, 'Left').getByRole('searchbox').press('Shift+Enter')
}

test('two hits from two folders are cut, pasted elsewhere, and put back', async ({ page }) => {
  await open(page, '*.txt')
  const [one, two] = [row(page, 'Left', 'empty.txt'), row(page, 'Left', 'ığdır gezisi.txt')]
  await expect(one).toContainText('Documents')
  await expect(two).toContainText('Documents/Çalışma notları')
  await one.click()
  await two.click({ modifiers: ['ControlOrMeta'] })
  await page.keyboard.press('ControlOrMeta+x')
  expect((await page.evaluate(() => navigator.clipboard.readText())).split('\n').toSorted()).toEqual(['empty.txt', 'ığdır gezisi.txt'].toSorted())
  for (const hit of [one, two]) await expect(hit).toContainText(', cut')

  // Among the hits, nobody sees where they would go.
  await page.keyboard.press('ControlOrMeta+v')
  await expect(page.getByText('Nothing was pasted, because this pane shows what a search has found, from many folders. Go back to the folder first.')).toBeVisible()
  await expect(one).toContainText(', cut')

  await page.keyboard.press('F6')
  await expect(grid(page, 'Right')).toBeFocused()
  await page.keyboard.press('ControlOrMeta+v')
  await expect(last(page, 'move')).toContainText('2 entries moved', { timeout: 15_000 })
  for (const name of ['empty.txt', 'ığdır gezisi.txt']) await expect(row(page, 'Right', name)).toBeVisible()
  for (const hit of [one, two]) await expect(hit).toContainText(', moved')

  await page.keyboard.press('ControlOrMeta+z')
  await expect(last(page, 'restore')).toBeVisible()
  for (const hit of [one, two]) await expect(hit).not.toContainText(', moved', { timeout: 15_000 })
  await one.click({ button: 'right' })
  await page.getByRole('menuitem', { name: 'Go to its folder' }).click()
  await expect(row(page, 'Left', 'Contracts')).toBeVisible()
  await expect(row(page, 'Left', 'empty.txt')).toHaveAttribute('aria-selected', 'true')
})

test('a second copy of two hits is beside each of them', async ({ page }) => {
  await open(page, '*.txt')
  await row(page, 'Left', 'empty.txt').click()
  await row(page, 'Left', 'ığdır gezisi.txt').click({ modifiers: ['ControlOrMeta'] })
  await page.keyboard.press('ControlOrMeta+d')
  await expect(page.getByText('These are in 2 folders, and each of them has a transfer of its own.')).toBeVisible()
  await expect(last(page, 'copy')).toContainText(/^2 files copied(?!, with warnings)/, { timeout: 15_000 })
  await pane(page, 'Left').getByRole('button', { name: 'Search again' }).press('Enter')
  await expect(row(page, 'Left', 'ığdır gezisi (2).txt')).toContainText('Documents/Çalışma notları')
  await expect(row(page, 'Left', 'empty (2).txt')).toBeVisible()
})

test('the search goes on while a drag looks into a folder that it has found', async ({ page }) => {
  await open(page, 'a', 1)
  const found = row(page, 'Left', 'Çalışma notları')
  await expect(found).toBeVisible()
  await page.evaluate(() => (fake.walks.pace = 0)) // it does not end before the drag
  const search = pane(page, 'Left').getByRole('region', { name: 'Search' })
  await row(page, 'Right', '2023 Garden').hover()
  await page.mouse.down()
  const box = await found.boundingBox()
  if (!box) throw new Error('nothing to hold it over')
  await page.mouse.move(box.x + 60, box.y + box.height / 2, { steps: 4 })
  await page.mouse.move(box.x + 61, box.y + box.height / 2)
  await expect(row(page, 'Left', 'ığdır gezisi.txt')).toBeVisible()
  await expect(search).toHaveCount(0)
  await page.mouse.move(400, 20, { steps: 3 })
  await page.mouse.up()
  await page.mouse.move(410, 24)
  await expect(search.getByRole('button', { name: 'Stop' })).toBeVisible()
  await expect(found).toBeInViewport()
  await page.evaluate(() => (fake.walks.pace = 100))
  await expect(search.getByRole('button', { name: 'Search again' })).toBeVisible()
  await expect(pane(page, 'Left').getByText(/It has stopped/)).toHaveCount(0)
  await expect(last(page, 'copy')).toHaveCount(0)
})
