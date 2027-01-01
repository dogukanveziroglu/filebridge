import { expect, type Page, test } from '@playwright/test'

// Addresses with the fake engine: that a real browser gets there with the keys alone, that the focus goes back to where the work is,
// that a link can be dropped, and that all of it has room.

const search = (page: Page) => page.getByRole('searchbox', { name: 'Search, or enter an address' })
/** What the right pane shows. */
const shown = (page: Page) => expect.poll(() => new URL(page.url()).searchParams.get('right'))

test('with the keys alone: an unknown server, another folder of a known one, and an address that is wrong', async ({ page }) => {
  await page.goto('/connections')
  await search(page).press('g')
  await page.keyboard.type('opher://nas.example')
  // What the field says about itself would cover the button.
  await expect(page.getByRole('button', { name: 'Connect', exact: true })).toBeVisible()
  await expect(page.locator('[popover]:popover-open')).toHaveCount(0)
  await page.keyboard.press('Enter')
  await expect(page.getByRole('alert')).toContainText('filebridge cannot use this address')
  await expect(search(page)).toBeFocused()

  await page.keyboard.press('ControlOrMeta+A')
  await page.keyboard.type('sftp://192.0.2.10/srv/backup-2/photos')
  await expect(page.getByRole('alert')).toBeHidden()
  await page.keyboard.press('Tab')
  await page.keyboard.press('Shift+Tab')
  await page.keyboard.press('Enter')
  const question = page.getByRole('dialog', { name: 'No connection shows this folder yet' })
  await expect(question.getByRole('button', { name: 'Open Backup server' })).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(search(page)).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(question).toBeVisible()
  await page.keyboard.press('Tab')
  await page.keyboard.press('Enter')
  await expect(page.getByRole('dialog', { name: 'Duplicate “Backup server”' })).toBeVisible()
  await page.keyboard.press('Enter')
  await shown(page).toMatch(/^c_new\w+:srv\/backup-2\/photos$/)

  await page.goto('/connections')
  await search(page).press('a')
  await page.keyboard.type('nna@files.example')
  await page.keyboard.press('Enter')
  await expect(page.getByRole('textbox', { name: 'Name (required)' })).toBeFocused()
  await expect(page.getByRole('textbox', { name: 'Server (required)' })).toHaveValue('files.example')
})

test('a link that is dropped on the page opens there', async ({ page }) => {
  await page.goto('/connections')
  const data = await page.evaluateHandle(() => {
    const transfer = new DataTransfer()
    transfer.setData('text/uri-list', 'sftp://backup@192.0.2.10/srv/backup/photos')
    return transfer
  })
  const title = page.getByRole('heading', { name: 'Connections' })
  await expect(search(page)).toBeVisible()
  await title.dispatchEvent('dragover', { dataTransfer: data })
  await expect(search(page)).toHaveAttribute('data-over', 'true')
  await title.dispatchEvent('drop', { dataTransfer: data })
  await shown(page).toBe('c_k3v7m2q9ab4x:photos')
  await expect(page.getByRole('region', { name: 'Right pane' }).getByText('2023 Garden')).toBeVisible()
})

test('on a narrow screen, the field, an error and the question have room', async ({ page }) => {
  await page.setViewportSize({ width: 380, height: 700 })
  await page.goto('/connections')
  const tooWide = () =>
    page.evaluate(() => [...document.querySelectorAll('main *, dialog[open] *')].filter((each) => each.getBoundingClientRect().right > innerWidth + 1).map((each) => each.outerHTML.slice(0, 80)))
  await search(page).fill(`gopher://${'long.'.repeat(60)}example`)
  await page.keyboard.press('Enter')
  await expect(page.getByRole('alert')).toBeVisible()
  expect(await tooWide()).toEqual([])
  await search(page).fill(`sftp://192.0.2.10/${'folder/'.repeat(60)}`)
  await page.keyboard.press('Enter')
  await expect(page.getByRole('dialog')).toBeVisible()
  expect(await tooWide()).toEqual([])
})
