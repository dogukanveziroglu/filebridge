import { expect, type Page, test } from '@playwright/test'

// The limits for the speed, with the fake engine: that a real browser gets there with the keys alone, and that everything has room, also in a
// narrow window.

/** What is wider than the window. The moving part of a bar without an end is cut off by its bar. */
const tooWide = (page: Page) =>
  page.evaluate(() =>
    [...document.querySelectorAll('main *, dialog[open], dialog[open] *')]
      .filter((each) => each.getBoundingClientRect().right > innerWidth + 1 && each.getBoundingClientRect().width > 1 && !each.closest('[role=tablist], [role=progressbar]'))
      .map((each) => `${each.tagName} ${each.textContent?.slice(0, 40)}`),
  )

for (const [name, width] of [['wide', 1280], ['narrow', 400]] as const) {
  test(`limits for some hours, and none for an hour, in a ${name} window`, async ({ page }) => {
    await page.setViewportSize({ width, height: 800 })
    await page.goto('/transfers')
    await page.getByRole('button', { name: 'Settings' }).press('Enter')
    await page.getByRole('menuitem', { name: 'Limit the speed…' }).press('Enter')
    const dialog = page.getByRole('dialog', { name: 'Limit the speed' })
    await dialog.getByRole('combobox', { name: 'Up, to servers' }).selectOption('2 MB/s')
    await dialog.getByRole('button', { name: 'Add hours' }).press('Enter')
    const hours = dialog.getByRole('group', { name: 'Hours 1' })
    await hours.getByRole('textbox', { name: 'To (required)' }).fill('06:30')
    await expect(hours.getByText('On the next day.')).toBeVisible()
    await hours.getByRole('combobox', { name: 'Down, from servers' }).selectOption('Other…')
    await hours.getByRole('textbox', { name: /^Down, from servers, in MB/ }).fill('1.5')
    expect(await tooWide(page)).toEqual([])
    if (process.env['SHOTS']) await page.screenshot({ path: `${process.env['SHOTS']}/${name}-dialog.png` })
    await page.keyboard.press('Enter')
    await expect(dialog).toBeHidden()
    const note = page.getByRole('region', { name: 'Speed' })
    await expect(note.getByRole('status')).toHaveText('Speed: at most 2 MB/s up, no limit down.')
    expect(await tooWide(page)).toEqual([])
    if (process.env['SHOTS']) await page.screenshot({ path: `${process.env['SHOTS']}/${name}-note.png` })
    await note.getByRole('button', { name: 'No limit for an hour' }).press('Enter')
    await expect(note.getByRole('status')).toContainText('All limits for the speed are off until ')
    await note.getByRole('button', { name: 'Limit the speed again' }).press('Enter')
    await expect(note.getByRole('status')).toHaveText('Speed: at most 2 MB/s up, no limit down.')
  })
}
