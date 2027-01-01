import { expect, type Page, test } from '@playwright/test'
import { whole } from './desktop'
import { left, open, watch } from './engine'

// A folder with 2,000 files at an SSH server, with the real engine. TestLargeFolderInBrowser in internal/acceptance runs this file, makes the
// files, and looks at all of them in the end.

const row = (page: Page, name: string) => left(page).getByRole('row', { name: new RegExp(`^${name}\\.txt`) })
const last = (page: Page, what: string) => page.getByRole('group', { name: `Last ${what}` })

test('with the keys alone to the end of 2,000 files, and the last one is deleted and put back', async ({ page }) => {
  test.setTimeout(120_000)
  const problems = watch(page)
  await open(page)
  await expect(left(page).getByText('2,000 entries', { exact: true })).toBeVisible({ timeout: 30_000 })
  await row(page, 'file 1').click()
  await page.keyboard.press('End')
  await expect(row(page, 'file 2000')).toBeInViewport(whole)
  await expect(row(page, 'file 2000')).toHaveAttribute('aria-selected', 'true')
  await expect(row(page, 'file 1')).toHaveCount(0) // only what is in sight is there

  await page.keyboard.press('Delete')
  await expect(last(page, 'deletion')).toContainText('1 entry moved to the trash')
  await expect(row(page, 'file 2000')).toHaveCount(0)
  await expect(row(page, 'file 1999')).toBeInViewport(whole)
  await page.keyboard.press('ControlOrMeta+z')
  await expect(last(page, 'restore')).toContainText('1 entry put back')
  await expect(row(page, 'file 2000')).toBeVisible()
  await page.keyboard.press('Home')
  await expect(row(page, 'file 1')).toBeInViewport(whole)
  await page.keyboard.press('ControlOrMeta+a')
  await expect(left(page).getByText(/^2,000 files selected/)).toBeVisible()
  expect(problems).toEqual([])
})
