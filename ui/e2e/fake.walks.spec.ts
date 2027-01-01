import { expect, type Page, test } from '@playwright/test'

// Searches in all folders below one and the sizes of folders, with the fake engine: that the keys alone are enough, that the hits come
// while somebody works with them, and that everything has room in a narrow window. Every other case is in search.test.tsx.

type Fake = { walks: { all: unknown[]; pace: number; hasSlowOnes: boolean; mostRequests: number } }
declare const fake: Fake

const computer = 'local:home/user'
const backup = 'c_k3v7m2q9ab4x:'
const media = 'c_w5t2hn6p3rzd:'

const pane = (page: Page, side: 'Left' | 'Right') => page.getByRole('region', { name: `${side} pane` })
const bar = (page: Page, side: 'Left' | 'Right' = 'Left') => pane(page, side).getByRole('region', { name: 'Search' })
const notes = (page: Page, side: 'Left' | 'Right' = 'Left') => pane(page, side).getByRole('region', { name: 'Notes' })
const row = (page: Page, side: 'Left' | 'Right', name: string) =>
  pane(page, side).getByRole('row', { name: new RegExp(`^${name.replaceAll('.', '\\.')}`) })

async function open(page: Page, left: string, right: string): Promise<void> {
  await page.goto(`/files?${new URLSearchParams({ left, right })}`)
  await expect(pane(page, 'Left').getByRole('row').nth(1)).toBeVisible()
  await page.evaluate(() => (fake.walks.hasSlowOnes = false))
}

/** What is wider than the window. */
const tooWide = (page: Page) =>
  page.evaluate(() =>
    [...document.querySelectorAll('main *')]
      .filter((each) => each.getBoundingClientRect().right > innerWidth + 1 && each.getBoundingClientRect().width > 1 && !each.closest('[role=tablist]'))
      .map((each) => `${each.tagName} ${each.textContent?.slice(0, 40)}`),
  )

test('with the keys alone: search, copy a hit, look at its folder, and come back', async ({ page }) => {
  await open(page, computer, backup)
  await expect(pane(page, 'Left').getByRole('grid')).toBeFocused()
  await page.keyboard.press('ControlOrMeta+f')
  await page.keyboard.type('*.ODS')
  await expect(pane(page, 'Left').getByRole('button', { name: 'Search all folders below' })).toBeVisible()
  await page.keyboard.press('Shift+Enter')
  const hit = row(page, 'Left', 'Ünite 3 – ölçüm.ods')
  await expect(hit).toContainText('Documents/Çalışma notları')
  await expect(bar(page)).toContainText('“*.ODS” in user: 1 found, 26 folders read')
  await expect(pane(page, 'Left').getByRole('grid')).toBeFocused()
  await page.keyboard.press('ArrowDown')
  await page.keyboard.press('ControlOrMeta+Enter')
  await expect(page.getByRole('group', { name: 'Last copy' })).toContainText('1 file copied', { timeout: 15_000 })
  await page.keyboard.press('Shift+F10')
  await page.getByRole('menuitem', { name: 'Go to its folder' }).press('Enter')
  await expect(row(page, 'Left', 'Ünite 3')).toHaveAttribute('aria-selected', 'true')
  await expect(row(page, 'Left', 'ığdır gezisi.txt')).toBeVisible()
  await page.keyboard.press('Alt+ArrowLeft')
  await expect(bar(page)).toContainText('1 found')
  await expect(pane(page, 'Left').getByRole('grid')).toBeFocused()
  await page.keyboard.press('Backspace')
  await expect(bar(page)).toHaveCount(0)
  await expect(row(page, 'Left', 'Documents')).toBeVisible()
  await expect(pane(page, 'Left').getByRole('grid')).toBeFocused()
})

test('hits that come above do not move the one below the pointer, and the back button of the browser finds them', async ({ page }) => {
  await open(page, computer, backup)
  await page.evaluate(() => (fake.walks.pace = 1))
  await pane(page, 'Right').getByRole('searchbox').fill('a')
  await pane(page, 'Right').getByRole('searchbox').press('Shift+Enter')
  const garden = row(page, 'Right', '2023 Garden')
  await garden.hover()
  const before = await garden.boundingBox()
  const found = async () => Number(/([\d,]+) found/.exec((await bar(page, 'Right').textContent()) ?? '')?.[1]?.replace(',', ''))
  const count = await found()
  await expect.poll(found, { timeout: 15_000 }).toBeGreaterThan(count + 500)
  expect((await garden.boundingBox())?.y).toBe(before?.y)
  await garden.dblclick()
  await expect(row(page, 'Right', 'IMG_00001.jpg')).toBeVisible()
  await expect.poll(() => page.evaluate(() => fake.walks.all.length)).toBe(0)
  await page.goBack()
  await expect(notes(page, 'Right')).toContainText('It has stopped because you have opened another folder.')
  await expect(garden).toBeInViewport()
})

test('ten thousand hits, a question about money, and sizes, also in a narrow window', async ({ page }) => {
  await open(page, media, backup)
  await pane(page, 'Left').getByRole('searchbox').fill('thumb_')
  await pane(page, 'Left').getByRole('button', { name: 'Search all folders below' }).click()
  await expect(notes(page)).toContainText('These are the first 10,000. To see the others, search for more of the name.', { timeout: 20_000 })
  await pane(page, 'Left').getByRole('grid').press('End')
  await expect(row(page, 'Left', 'thumb_010000.webp')).toBeVisible()

  await pane(page, 'Left').getByRole('searchbox').fill('master-7.mov')
  await pane(page, 'Left').getByRole('searchbox').press('Enter')
  await expect(notes(page)).toContainText('and the service may charge for them. Go on?')
  await notes(page).getByRole('button', { name: 'Go on' }).press('Enter')
  await expect(row(page, 'Left', 'master-7.mov')).toBeVisible()
  await expect(notes(page).getByRole('alert')).toHaveCount(0)

  await row(page, 'Right', 'daily').click()
  await page.keyboard.press('ControlOrMeta+a')
  await page.keyboard.press('Shift+F10')
  await page.getByRole('menuitem', { name: /^Work out the sizes of \d+ folders$/ }).click()
  await expect(row(page, 'Right', 'links')).toContainText('at least 7.97 MB', { timeout: 20_000 })
  await expect(pane(page, 'Right').getByText(/^\d+ folders selected, at least [\d.]+ GB$/)).toBeVisible({ timeout: 20_000 })
  await row(page, 'Right', 'links').getByText('at least').hover()
  await expect(page.locator('[popover=manual]:popover-open')).toContainText('1 folder could not be read, or not completely.')

  await pane(page, 'Right').getByRole('searchbox').fill('a')
  await pane(page, 'Right').getByRole('searchbox').press('Shift+Enter')
  await notes(page, 'Right').getByText('Which folders').click()
  for (const width of [900, 640, 400]) {
    await page.setViewportSize({ width, height: 800 })
    await expect(bar(page, 'Right').getByRole('button', { name: 'Back to the folder' })).toBeInViewport()
    await expect(row(page, 'Right', 'daily')).toBeInViewport()
    expect(await tooWide(page)).toEqual([])
  }
})
