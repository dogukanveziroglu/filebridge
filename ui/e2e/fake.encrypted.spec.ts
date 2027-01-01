import { readFileSync } from 'node:fs'
import { expect, type Page, test } from '@playwright/test'
import { clipboard, fillClipboard } from './desktop'

// Encrypted folders with the fake engine: that the keys alone are enough, that the password is on the screen once and in no storage, that
// the sheet can be saved, and that everything has room in a narrow window.

interface File {
  kind: 'file'
  size: number
  mtime: null
}
interface Folder {
  children: Map<string, File>
}
declare const fake: { connections: { label: string; tree: { children: Map<string, Folder> } }[] }

const backup = 'c_k3v7m2q9ab4x'
const files = (right: string, left = 'local:home/user/Documents') => `/files?${new URLSearchParams({ left, right })}`
const pane = (page: Page, side: 'Left' | 'Right') => page.getByRole('region', { name: `${side} pane` })
const row = (page: Page, name: string, side: 'Left' | 'Right' = 'Right') => pane(page, side).getByRole('row', { name: new RegExp(`^${name}`) })
const shown = (page: Page) => page.getByRole('group', { name: 'Password', exact: true })

/** What is wider than the window, or than the dialog that it is in. */
const tooWide = (page: Page) =>
  page.evaluate(() => {
    const edge = document.querySelector('dialog[open]')?.getBoundingClientRect().right ?? innerWidth
    return [...document.querySelectorAll('main *, dialog[open], dialog[open] *')]
      .filter((each) => !document.querySelector('dialog[open]') || each.closest('dialog[open]'))
      .filter((each) => each.getBoundingClientRect().right > Math.min(edge, innerWidth) + 1 && each.getBoundingClientRect().width > 1 && !each.closest('[role=tablist]'))
      .map((each) => `${each.tagName} ${each.textContent?.slice(0, 40)}`)
  })

/** Makes an encrypted folder through the menu of the pane, and returns its password. */
async function make(page: Page, side: 'Left' | 'Right' = 'Right', name = 'Vault'): Promise<string> {
  await expect(row(page, 'daily', side)).toBeVisible()
  await pane(page, side).getByRole('grid').click({ button: 'right', position: { x: 60, y: 400 } })
  await page.getByRole('menuitem', { name: 'New encrypted folder…' }).click()
  await page.getByRole('textbox', { name: 'Name (required)' }).fill(name)
  await page.getByRole('button', { name: 'Create' }).click()
  await expect(shown(page)).toBeVisible()
  const password = (await shown(page).textContent()) ?? ''
  await page.getByRole('checkbox', { name: 'I have saved it in a safe place' }).check()
  await page.getByRole('button', { name: 'Done' }).click()
  await expect(page.getByRole('dialog')).toHaveCount(0)
  await expect(pane(page, side).getByText('This folder is empty')).toBeVisible()
  return password
}

test('a new Cryptomator vault and its backup fit in a narrow window', async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 700 })
  await page.goto(files('local:srv', `${backup}:`))
  await row(page, 'photos', 'Left').click({ button: 'right' })
  await page.getByRole('menuitem', { name: 'New encrypted folder…' }).click()
  const form = page.getByRole('dialog', { name: 'New encrypted folder' })
  await form.getByLabel('Name (required)').fill('Letters')
  await form.getByRole('radio', { name: /Cryptomator/ }).check()
  expect(await tooWide(page)).toEqual([])
  await form.getByRole('checkbox', { name: 'Generate a passphrase' }).check()
  expect(await tooWide(page)).toEqual([])
  await form.getByRole('checkbox', { name: 'I have saved the passphrase' }).check()
  await form.getByRole('button', { name: 'Create' }).click()
  const backupDialog = page.getByRole('dialog', { name: 'Back up the vault keys' })
  await expect(backupDialog).toBeVisible()
  expect(await tooWide(page)).toEqual([])
  const [download] = await Promise.all([page.waitForEvent('download'), backupDialog.getByRole('button', { name: 'Download key backup' }).click()])
  expect(download.suggestedFilename()).toBe('Vault keys of Letters.zip')
  await backupDialog.getByRole('button', { name: 'Done' }).click()
  await expect(pane(page, 'Left').getByText('This folder is empty')).toBeVisible()
})

test('an open vault of Cryptomator accepts files and puts one back, and its raw folder stays untouched', async ({ page }) => {
  await page.goto(files('c_7yq4d2xj5mce:Private vault'))
  const right = pane(page, 'Right')
  await right.getByRole('button', { name: 'Open it…' }).click()
  const dialog = page.getByRole('dialog', { name: 'Open the vault “Private vault”' })
  await dialog.getByLabel('Passphrase', { exact: true }).fill('open sesame')
  await dialog.getByRole('button', { name: 'Open' }).click()
  await expect(row(page, 'Passport scan.pdf')).toBeVisible()
  await row(page, 'empty.txt', 'Left').click()
  await page.keyboard.press('ControlOrMeta+Enter')
  await row(page, 'empty.txt').click()
  await page.keyboard.press('F2')
  await page.getByRole('dialog').getByRole('textbox').fill('memo.txt')
  await page.keyboard.press('Enter')
  await row(page, 'memo.txt').click()
  await page.keyboard.press('Delete')
  await expect(row(page, 'memo.txt')).toHaveCount(0)
  await page.keyboard.press('ControlOrMeta+z')
  await expect(row(page, 'memo.txt')).toBeVisible()
  await page.goBack()
  await row(page, 'vault.cryptomator').click()
  await expect(right.getByRole('button', { name: 'Delete' })).toBeDisabled()
  await expect(row(page, 'memo.txt')).toHaveCount(0)
  await expect(row(page, 'empty.txt', 'Left')).toBeVisible()
})

test('with the keys alone: a new encrypted folder, its sheet, and a file in it', async ({ page }) => {
  await page.goto(files(`${backup}:`))
  await row(page, 'photos').click()
  await page.keyboard.press('Shift+F10')
  // The menu goes round, and what is about the folder is at its end.
  for (let n = 0; n < 3; n++) await page.keyboard.press('ArrowUp')
  await expect(page.getByRole('menuitem', { name: 'New encrypted folder…' })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(page.getByRole('textbox', { name: 'Name (required)' })).toBeFocused()
  await page.keyboard.type('Vault')
  await page.keyboard.press('Enter')

  const kept = page.getByRole('dialog', { name: 'This is the only key to this folder' })
  await expect(shown(page)).toBeFocused()
  const password = (await shown(page).textContent()) ?? ''
  expect(password).toMatch(/^([2-9A-Z]{5}-){4}[2-9A-Z]{5}$/)
  // An Enter too many, or Escape twice, closes nothing.
  for (const key of ['Enter', 'Escape', 'Escape', 'Escape']) await page.keyboard.press(key)
  await expect(kept).toContainText('Save the password first')
  await kept.getByRole('button', { name: 'Save the recovery sheet' }).focus()
  const [download] = await Promise.all([page.waitForEvent('download'), page.keyboard.press('Enter')])
  expect(download.suggestedFilename()).toBe('Recovery sheet of Vault.txt')
  expect(readFileSync(await download.path(), 'utf8')).toContain(password)
  await page.keyboard.press('Tab')
  await expect(kept.getByRole('checkbox', { name: 'I have saved it in a safe place' })).toBeFocused()
  await page.keyboard.press('Space')
  await page.keyboard.press('Tab')
  await expect(kept.getByRole('button', { name: 'Done' })).toBeFocused()
  await page.keyboard.press('Enter')

  await expect(pane(page, 'Right').getByText('This folder is empty')).toBeVisible()
  await expect(pane(page, 'Right').getByRole('grid')).toBeFocused()
  await row(page, 'empty.txt', 'Left').click()
  await page.keyboard.press('ControlOrMeta+Enter')
  await expect(row(page, 'empty.txt')).toBeVisible()
  // At the server it is noise, with a way back to where it is not.
  await page.goBack()
  await row(page, 'photos').dblclick()
  await expect(row(page, 'Vault')).toContainText('encrypted, see “Vault”')
  const stored = await page.evaluate(() => {
    const all = [localStorage, sessionStorage].flatMap((storage) => Array.from({ length: storage.length }, (_, n) => storage.getItem(storage.key(n) ?? '')))
    return JSON.stringify([all, history.state, location.href, document.cookie, document.body.textContent])
  })
  expect(stored).not.toContain(password)
})

test('a page that still has the only copy of a password asks before it goes', async ({ page }) => {
  await page.goto(files(`${backup}:`))
  await expect(row(page, 'daily')).toBeVisible()
  await row(page, 'photos').click({ button: 'right' })
  await page.getByRole('menuitem', { name: 'New encrypted folder…' }).click()
  await page.getByRole('textbox', { name: 'Name (required)' }).fill('Vault')
  await page.keyboard.press('Enter')
  await expect(shown(page)).toBeVisible()
  await page.getByRole('button', { name: 'Copy', exact: true }).click()
  // Not by closing it: WebKit waits only 50 ms for the answer of a page then, and a busy computer needs longer.
  const asked = page.waitForEvent('dialog')
  const reload = page.evaluate(() => window.location.reload())
  const question = await asked
  expect(question.type()).toBe('beforeunload')
  await question.dismiss()
  await reload
  await expect(shown(page)).toBeVisible()
})

test('a password that somebody marks and copies by hand is the one on the screen, also after “Copy” has failed', { tag: '@clipboard' }, async ({ page }) => {
  await page.goto(files(`${backup}:`))
  await row(page, 'photos').click({ button: 'right' })
  await page.getByRole('menuitem', { name: 'New encrypted folder…' }).click()
  await page.getByRole('textbox', { name: 'Name (required)' }).fill('Vault')
  await page.keyboard.press('Enter')
  const password = await shown(page).textContent()
  const copied = async () => {
    await fillClipboard(page, 'something else')
    await page.keyboard.press('ControlOrMeta+c')
    return clipboard(page)
  }
  await shown(page).click()
  expect(await copied()).toBe(password)
  await page.evaluate(() => {
    navigator.clipboard.writeText = () => Promise.reject(new Error('not allowed'))
  })
  await page.getByRole('button', { name: 'Copy', exact: true }).click()
  await expect(page.getByText('It is selected now, so copy it yourself.')).toBeVisible()
  expect(await copied()).toBe(password)
})

test('a mistake under “More” is shown, also after somebody has folded that part', async ({ page }) => {
  await page.goto(files(`${backup}:`))
  await row(page, 'photos').click({ button: 'right' })
  await page.getByRole('menuitem', { name: 'New encrypted folder…' }).click()
  await page.getByRole('textbox', { name: 'Name (required)' }).fill('Vault')
  const more = page.getByText('More', { exact: true })
  await more.click()
  await page.getByRole('checkbox', { name: 'I choose the password myself' }).check()
  await page.getByRole('textbox', { name: 'Password', exact: true }).fill('correct horse battery')
  await more.click()
  await page.getByRole('button', { name: 'Create' }).click()
  await expect(page.getByText('The two are not the same.')).toBeVisible()
  await expect(page.getByRole('textbox', { name: 'The same password again' })).toBeFocused()
})

test('grey entries look like that, have a tip, and nothing can be done with them', async ({ page }) => {
  await page.goto(files(`${backup}:`))
  await make(page)
  await page.evaluate(() => {
    const server = fake.connections.find(({ label }) => label === 'Backup server')?.tree.children.get('Vault')
    server?.children.set('.DS_Store', { kind: 'file', size: 6_148, mtime: null })
    server?.children.set('notes of somebody else.txt', { kind: 'file', size: 12, mtime: null })
  })
  await pane(page, 'Right').getByRole('button', { name: 'Reload' }).click()
  const grey = row(page, 'notes of somebody else')
  await expect(grey).toHaveAttribute('aria-disabled', 'true')
  await grey.locator('bdi').hover()
  await expect(page.locator('[popover]:popover-open')).toHaveText('Not encrypted with the password of this folder')
  await grey.click({ force: true }) // it says itself that it is disabled
  await page.keyboard.press('ControlOrMeta+a')
  await expect(grey).toHaveAttribute('aria-selected', 'false')
  await expect(pane(page, 'Right').getByRole('button', { name: 'Delete' })).toBeDisabled()
  const colours = await page.evaluate(() => [...document.querySelectorAll('[aria-disabled=true][role=row] bdi')].map((each) => getComputedStyle(each).color))
  const usual = await row(page, 'Contracts', 'Left').locator('bdi').evaluate((each) => getComputedStyle(each).color)
  expect(colours).not.toContain(usual)
})

for (const width of [360, 720, 1280]) {
  test(`everything has room in a window of ${width} pixels`, { tag: '@clipboard' }, async ({ page }) => {
    await page.setViewportSize({ width, height: 700 })
    await page.goto(files('local:srv', `${backup}:`))
    await row(page, 'photos', 'Left').click({ button: 'right' })
    await page.getByRole('menuitem', { name: 'New encrypted folder…' }).click()
    await page.getByText('More', { exact: true }).click()
    await page.getByRole('checkbox', { name: 'I choose the password myself' }).check()
    await page.getByRole('textbox', { name: 'Name (required)' }).fill('A folder with a rather long name for things that nobody else should read')
    const password = 'w'.repeat(90)
    await page.getByRole('textbox', { name: 'Password', exact: true }).fill(password)
    await page.getByRole('textbox', { name: 'The same password again' }).fill(password)
    expect(await tooWide(page)).toEqual([])
    await page.getByRole('button', { name: 'Create' }).click()
    await expect(shown(page)).toBeVisible()
    expect(await tooWide(page)).toEqual([])
    await page.getByRole('checkbox', { name: 'I have saved it in a safe place' }).check()
    await page.getByRole('button', { name: 'Done' }).click()
    await expect(page.getByRole('dialog')).toHaveCount(0)
    // At the server, a button has the whole name in it, and so has the question before something plain gets there.
    await page.goBack()
    await row(page, 'photos', 'Left').dblclick()
    await row(page, '2023 Garden', 'Left').click()
    await page.keyboard.press('ControlOrMeta+c')
    await row(page, 'A folder', 'Left').dblclick()
    const open = await page.getByRole('note').getByRole('button', { name: /^Open/ }).boundingBox()
    expect((open?.x ?? width) + (open?.width ?? 0)).toBeLessThanOrEqual(width)
    await page.keyboard.press('ControlOrMeta+v')
    const question = page.getByRole('dialog', { name: 'This folder is encrypted' })
    await expect(question).toBeVisible()
    const [around, inside] = await Promise.all([question.boundingBox(), question.getByRole('button', { name: /^Open/ }).boundingBox()])
    expect(inside?.x).toBeGreaterThan(around?.x ?? width)
    await page.goto('/connections?add=combine')
    await expect(page.getByRole('textbox', { name: 'Name (required)' })).toBeFocused()
    await page.getByRole('button', { name: 'Add a folder' }).click()
    expect(await tooWide(page)).toEqual([])
  })
}

test('in a narrow list, one that is built on another stands below it', async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 1000 })
  await page.goto(files('local:srv', `${backup}:`))
  const name = 'w'.repeat(75) // it is in the row of the server too
  await make(page, 'Left', name)
  await page.getByRole('link', { name: 'Connections' }).click()
  const vault = page.getByRole('listitem', { name })
  await expect(vault).toContainText('encrypted')
  const [above, below] = await Promise.all([page.getByRole('listitem', { name: 'Backup server' }).boundingBox(), vault.boundingBox()])
  expect((below?.x ?? 0) - (above?.x ?? 0)).toBeGreaterThan(8)
  expect(await tooWide(page)).toEqual([])
})
