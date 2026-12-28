import { expect, type Page, test } from '@playwright/test'

// The clipboard, and dragging with Shift and over folders, with the fake engine. Only a real browser has a clipboard,
// sends the events for its keys, and carries something from one place to another.

const downloads = 'local:home/user/Downloads'
const photos = 'c_k3v7m2q9ab4x:photos' // "Backup server"

const pane = (page: Page, side: 'Left' | 'Right') => page.getByRole('region', { name: `${side} pane` })
const grid = (page: Page, side: 'Left' | 'Right') => pane(page, side).getByRole('grid')
const row = (page: Page, side: 'Left' | 'Right', name: string) =>
  pane(page, side).getByRole('row', { name: new RegExp(`^${name.replaceAll(/[.()]/g, String.raw`\$&`)}`) })
const last = (page: Page, what: string) => page.getByRole('group', { name: `Last ${what}` })
const clipboard = (page: Page) => page.evaluate(() => navigator.clipboard.readText())

test.beforeEach(async ({ context }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write'])
})

async function open(page: Page, left: string, right: string): Promise<void> {
  await page.goto(`/files?${new URLSearchParams({ left, right })}`)
  await expect(grid(page, 'Right').getByRole('row').nth(1)).toBeVisible()
}

test('copy, cut and paste with the keys', async ({ page }) => {
  await open(page, 'local:home/user/Documents', photos)
  await row(page, 'Left', 'empty.txt').click()
  await row(page, 'Left', 'Budget 2026.xlsx').click({ modifiers: ['ControlOrMeta'] })
  await page.keyboard.press('ControlOrMeta+c')
  expect((await clipboard(page)).split('\n').toSorted()).toEqual(['Budget 2026.xlsx', 'empty.txt'])
  await page.keyboard.press('F6')
  await expect(grid(page, 'Right')).toBeFocused()
  await page.keyboard.press('ControlOrMeta+v')
  await expect(row(page, 'Right', 'empty.txt')).toBeVisible({ timeout: 15_000 })
  await expect(row(page, 'Left', 'empty.txt')).toBeVisible()

  // Into its own folder it goes with another name.
  await row(page, 'Right', 'empty.txt').click()
  await page.keyboard.press('ControlOrMeta+c')
  await page.keyboard.press('ControlOrMeta+v')
  await expect(row(page, 'Right', 'empty (2).txt')).toBeVisible({ timeout: 15_000 })

  // A cut only marks the row, until it is pasted or taken back.
  await row(page, 'Right', 'empty (2).txt').click()
  await page.keyboard.press('ControlOrMeta+x')
  await expect(row(page, 'Right', 'empty (2).txt')).toContainText('cut')
  await page.keyboard.press('Escape')
  await expect(row(page, 'Right', 'empty (2).txt')).not.toContainText('cut')
  await row(page, 'Right', 'empty (2).txt').click()
  await page.keyboard.press('ControlOrMeta+x')
  await row(page, 'Right', '2023 Garden').dblclick()
  await expect(pane(page, 'Right').getByText('520 entries', { exact: true })).toBeVisible()
  await page.keyboard.press('ControlOrMeta+v')
  await expect(last(page, 'move')).toContainText('1 entry moved')
  await pane(page, 'Right').getByRole('searchbox').fill('empty')
  await expect(row(page, 'Right', 'empty (2).txt')).toBeVisible()

  await grid(page, 'Right').focus()
  await page.keyboard.press('ControlOrMeta+v')
  await expect(page.getByText(/^There is nothing to paste/)).toBeVisible()
})

test('what was copied last wins, also a text and what another tab has copied', async ({ page, context }) => {
  await open(page, downloads, photos)
  await row(page, 'Left', 'driver-package.zip').click()
  await page.keyboard.press('ControlOrMeta+c')
  // The same name in another tab, but from somewhere else.
  const other = await context.newPage()
  await open(other, photos, downloads)
  await row(other, 'Right', 'driver-package.zip').click()
  await other.keyboard.press('ControlOrMeta+c')
  await page.bringToFront()
  await grid(page, 'Right').focus()
  await page.keyboard.press('ControlOrMeta+v')
  await expect(page.getByText(/something else was copied after these files/)).toBeVisible()
  await expect(last(page, 'copy')).toHaveCount(0)

  // A text that was marked in the page is copied, and not the rows.
  await row(page, 'Left', 'driver-package.zip').click()
  await page.keyboard.press('ControlOrMeta+c')
  const mark = () => page.getByText(/something else was copied after these files/).evaluate((text) => getSelection()?.selectAllChildren(text))
  await mark()
  await page.keyboard.press('ControlOrMeta+c')
  expect(await clipboard(page)).toMatch(/^Nothing was pasted/)
  // It does not stay marked when somebody goes on with the files.
  await row(page, 'Left', 'sources.tar.zst').click()
  await page.keyboard.press('ControlOrMeta+c')
  expect(await clipboard(page)).toBe('sources.tar.zst')
  await mark()
  await page.keyboard.press('ControlOrMeta+a')
  await page.keyboard.press('ControlOrMeta+c')
  expect((await clipboard(page)).split('\n')).toContain('driver-package.zip')
})

test('the menu copies, pastes, and gives the list as text', async ({ page }) => {
  await open(page, downloads, photos)
  await row(page, 'Left', 'sources.tar.zst').click({ button: 'right' })
  await page.getByRole('menuitem', { name: /^Copy ?Ctrl\+C/ }).click()
  expect(await clipboard(page)).toBe('sources.tar.zst')
  await grid(page, 'Right').getByRole('row').nth(1).click({ button: 'right' })
  await page.getByRole('menuitem', { name: /^Paste "sources\.tar\.zst"/ }).click()
  await expect(row(page, 'Right', 'sources.tar.zst')).toBeVisible({ timeout: 15_000 })

  await row(page, 'Left', 'sources.tar.zst').click({ button: 'right' })
  await page.getByRole('menuitem', { name: 'Copy the list as…' }).click()
  const forms = page.getByRole('menu', { name: 'Copy the list as' })
  await expect(forms.getByRole('menuitem', { name: 'Names' })).toBeFocused()
  await forms.getByRole('menuitem', { name: 'Paths' }).click()
  expect(await clipboard(page)).toBe('/home/user/Downloads/sources.tar.zst')
  await expect(grid(page, 'Left')).toBeFocused()

  // The keys alone lead there, too, also for the whole list.
  await page.keyboard.press('ControlOrMeta+a')
  await page.keyboard.press('Shift+F10')
  for (const key of ['End', 'ArrowUp', 'ArrowUp', 'Enter']) await page.keyboard.press(key)
  await expect(forms.getByRole('menuitem', { name: 'Names' })).toBeFocused()
  await page.keyboard.press('End')
  await page.keyboard.press('Enter')
  const table = (await clipboard(page)).split('\n').map((line) => line.split('\t')[0])
  expect(table[0]).toBe('Name')
  expect(table).toEqual(expect.arrayContaining(['driver-package.zip', 'sources.tar.zst']))
})

/** Takes something with the mouse and carries it over the middle of something else. */
async function carry(page: Page, from: ReturnType<typeof row>, to: ReturnType<typeof row>): Promise<{ x: number; y: number }> {
  await from.hover()
  await page.mouse.down()
  const box = await to.boundingBox()
  if (!box) throw new Error('nothing to drop on')
  const at = { x: box.x + 60, y: box.y + box.height / 2 }
  await page.mouse.move(at.x, at.y, { steps: 4 })
  // Something is held over a row only from the second event on.
  await page.mouse.move(at.x + 1, at.y)
  return at
}

test('with Shift, a drop asks and then moves', async ({ page }) => {
  await open(page, 'local:home/user/Documents', photos)
  await carry(page, row(page, 'Left', 'empty.txt'), row(page, 'Right', '2023 Garden'))
  await page.keyboard.down('Shift')
  await page.mouse.up()
  await page.keyboard.up('Shift')
  const question = page.getByRole('dialog', { name: 'Move "empty.txt" to "2023 Garden"?' })
  await expect(question).toContainText('The originals go to the trash of "This computer"')
  await question.getByRole('button', { name: 'Cancel' }).click()
  await expect(last(page, 'move')).toHaveCount(0)

  await carry(page, row(page, 'Left', 'empty.txt'), row(page, 'Right', '2023 Garden'))
  await page.keyboard.down('Shift')
  await page.mouse.up()
  await page.keyboard.up('Shift')
  await question.getByRole('button', { name: 'Move' }).press('Enter')
  await expect(row(page, 'Left', 'empty.txt')).toHaveCount(0, { timeout: 15_000 })
  await expect(last(page, 'move')).toContainText('1 entry moved')
})

test('a folder opens if something is held over it, and the pane goes back if nothing is dropped there', async ({ page }) => {
  await open(page, 'local:home/user', photos)
  const before = page.url()
  // Within one pane: the row that is dragged goes away with its folder.
  const at = await carry(page, row(page, 'Left', 'Downloads'), row(page, 'Left', 'Documents'))
  await expect(row(page, 'Left', 'Contracts')).toBeVisible()
  // The pointer has not moved, so nothing else opens by itself.
  await page.mouse.move(at.x + 700, 20, { steps: 3 })
  await page.mouse.up()
  await page.mouse.move(at.x + 710, 24)
  await expect(row(page, 'Left', 'Downloads')).toBeVisible()
  expect(page.url()).toBe(before)
  await expect(last(page, 'copy')).toHaveCount(0)

  // With a drop, it stays there, and the button leads back.
  await carry(page, row(page, 'Right', '2023 Garden'), row(page, 'Left', 'Documents'))
  await expect(row(page, 'Left', 'Contracts')).toBeVisible()
  await carryOn(page, row(page, 'Left', 'Projects'))
  await expect(last(page, 'copy')).toBeVisible()
  await expect(row(page, 'Left', 'Projects')).toBeVisible()
  await pane(page, 'Left').getByRole('button', { name: 'Back', exact: true }).click()
  await expect(row(page, 'Left', 'Downloads')).toBeVisible()
})

/** Drops what the mouse has. */
async function carryOn(page: Page, to: ReturnType<typeof row>): Promise<void> {
  const box = await to.boundingBox()
  if (!box) throw new Error('nothing to drop on')
  await page.mouse.move(box.x + 60, box.y + box.height / 2)
  await page.mouse.move(box.x + 61, box.y + box.height / 2)
  await page.mouse.up()
}

test('a server that does not answer can be left with one button', async ({ page }) => {
  await open(page, downloads, 'c_k3v7m2q9ab4x:')
  await row(page, 'Right', 'very slow').dblclick()
  await expect(pane(page, 'Right').getByText('Still waiting for Backup server')).toBeVisible()
  await pane(page, 'Right').getByRole('button', { name: 'Stop' }).click()
  await expect(row(page, 'Right', 'very slow')).toBeVisible()
  await expect(grid(page, 'Right')).toBeFocused()
})
