import { expect, type Page, test } from '@playwright/test'
import { ask, lastCopy, left, open, right, watch } from './engine'

// Copies that replace files, with the real engine, from this computer to an SSH server: an update, the choice to
// replace everything, what can never do that, and the old versions, saved here and in the trash. TestReplaceInBrowser in
// internal/acceptance runs this file, has the files on both sides, and looks at both disks in the end.

const row = (pane: ReturnType<typeof left>, name: string) => pane.getByRole('row', { name: new RegExp(`^${name}`) })
const trash = (page: Page) => page.getByRole('grid', { name: 'Trash' })
const entry = (page: Page, name: string) => trash(page).getByRole('row', { name: new RegExp(`^${name}`) })
const tab = (page: Page, name: 'Deleted' | 'Replaced') => page.getByRole('tab', { name: new RegExp(`^${name}`) })
const rule = (page: Page) => page.getByRole('button', { name: /^If a name exists/ })
const toFiles = (page: Page) => page.getByRole('link', { name: 'Files', exact: true }).click()

async function choose(page: Page, name: RegExp): Promise<void> {
  await rule(page).click()
  await page.getByRole('menuitemradio', { name }).click()
}

/** Copies one thing to the server, and waits until the line below the panes says this. */
async function copy(page: Page, name: string, result: string): Promise<void> {
  const details = lastCopy(page).getByRole('link', { name: 'Show details' })
  // The line belongs to the copy before until the engine has answered.
  const before = (await details.isVisible()) ? await details.getAttribute('href') : null
  await row(left(page), name).click()
  await left(page).getByRole('button', { name: /^Copy to/ }).click()
  await expect(details).not.toHaveAttribute('href', before ?? '')
  await expect(lastCopy(page)).toContainText(result)
}

test('update and replace files at a server, and find the old versions in the trash', async ({ page }) => {
  test.setTimeout(120_000)
  const problems = watch(page)
  await open(page)
  const { server } = await ask<{ server: string }>('places')
  // This computer begins in the home folder, and the other pane at the server.
  await expect(row(left(page), 'site')).toBeVisible()
  await expect(row(right(page), 'site')).toBeVisible()

  await test.step('an update copies what has changed, and the next one nothing', async () => {
    await choose(page, /^Replace it only if the new one is newer/)
    await expect(rule(page)).toHaveText('If a name exists: replace it if newer (only with "Copy to")')
    await copy(page, 'site', '2 files copied, 1 replaced, 1 unchanged')
    await copy(page, 'site', 'Everything was up to date: 3 files')
    await expect(lastCopy(page).getByRole('link', { name: 'Old versions' })).toHaveCount(0)
  })

  await test.step('a file is replaced, and one key does not take that back', async () => {
    await choose(page, /^Replace it: /)
    await copy(page, 'letter\\.txt', '1 file copied, 1 replaced')
    await expect(lastCopy(page).getByRole('button', { name: 'Put back' })).toHaveCount(0)
    await page.keyboard.press('ControlOrMeta+z')
    await expect(page.getByText(/^A copy that has replaced files cannot be undone in one step\. The old versions went to the trash/)).toBeVisible()
    await page.getByRole('button', { name: 'Close this message' }).click()
  })

  await test.step('the old version is saved here, once there is a folder for it', async () => {
    await row(right(page), 'letter\\.txt').click({ button: 'right' })
    await page.getByRole('menuitem', { name: 'Old versions…' }).click()
    const versions = page.getByRole('dialog', { name: 'Old versions of "letter.txt"' })
    const only = versions.getByRole('list', { name: 'Versions' }).getByRole('listitem')
    await expect(only).toHaveCount(1)
    await expect(only).toContainText('Replaced by filebridge')
    const save = only.getByRole('button', { name: /^Save to this computer/ })
    await save.click()
    await expect(only.getByRole('alert')).toContainText('does not exist on this computer; make it, or choose another one.')
    await only.getByRole('button', { name: 'Choose a folder' }).click()
    const choice = page.getByRole('dialog', { name: 'Save old versions in another folder' })
    await choice.getByRole('button', { name: 'site', exact: true }).click()
    await expect(choice.getByRole('textbox', { name: 'Folder' })).toHaveValue(/\/site$/)
    await choice.getByRole('button', { name: 'Use this folder' }).click()
    await save.click()
    await expect(only).toContainText(/Saved as “.*\/site\/letter \(.*\)\.txt”\.$/)
    await page.keyboard.press('Escape')
    await expect(versions).toHaveCount(0)
    // The rule below the panes is about what is selected, and that has to be nothing at the server.
    await expect(right(page).getByRole('grid')).toBeFocused()
    await page.keyboard.press('Escape')
    await row(left(page), 'letter\\.txt').click()
  })

  await test.step('a drop replaces nothing, whatever is chosen', async () => {
    await expect(rule(page)).toHaveText('If a name exists: replace it (only with "Copy to")')
    await row(left(page), 'letter\\.txt').dragTo(right(page).getByRole('grid'))
    await expect(row(right(page), 'letter \\(2\\)\\.txt')).toBeVisible()
    await expect(lastCopy(page)).toContainText(/^1 file copied(?!, with warnings)/)
  })

  await test.step('the old versions have a list of their own, to which their copy leads', async () => {
    await page.getByRole('link', { name: 'Transfers', exact: true }).click()
    await page.getByRole('listitem').filter({ hasText: '1 replaced' }).first().getByRole('button', { name: 'Old versions' }).click()
    await expect(tab(page, 'Replaced')).toHaveAttribute('aria-selected', 'true')
    await expect(tab(page, 'Replaced')).toContainText('2')
    await expect(tab(page, 'Deleted')).toContainText('1')
    await expect(entry(page, 'index\\.html')).toBeVisible()
    await expect(entry(page, 'letter\\.txt')).toBeVisible()
    await expect(entry(page, 'report\\.txt')).toHaveCount(0)
  })

  await test.step('an old version comes back beside the new one', async () => {
    await entry(page, 'index\\.html').click()
    await page.getByRole('button', { name: 'Put back' }).click()
    await expect(page.getByText('Put back as "index (2).html", because its old name is taken.')).toBeVisible()
    await expect(entry(page, 'index\\.html')).toHaveCount(0)
  })

  await test.step('all old versions go for good, and what was deleted stays', async () => {
    await page.getByRole('button', { name: `Delete all old versions of "${server}"` }).click()
    const question = page.getByRole('dialog', { name: 'Delete 1 old version for good?' })
    await expect(question).toContainText(`These are all old versions from "${server}". What was deleted stays in the trash.`)
    await expect(question.getByRole('button', { name: 'Keep it' })).toBeFocused()
    await question.getByRole('button', { name: 'Delete for good' }).press('Enter')
    await expect(page.getByText('1 entry deleted for good')).toBeVisible()
    await expect(tab(page, 'Replaced')).toContainText('0')
    await tab(page, 'Deleted').click()
    await expect(entry(page, 'report\\.txt')).toBeVisible()
  })

  await test.step('the choice ends with the page', async () => {
    await toFiles(page)
    await expect(rule(page)).toHaveText('If a name exists: replace it (only with "Copy to")')
    await page.reload()
    // A copy needs both folders, and the one at the server can come later.
    for (const pane of [left(page), right(page)]) await expect(row(pane, 'site')).toBeVisible()
    await expect(rule(page)).toHaveText('If a name exists: keep both')
    await copy(page, 'notes\\.txt', '1 file copied')
    await expect(row(right(page), 'notes\\.txt')).toBeVisible()
  })

  expect(problems).toEqual([])
})
